package underworldmap

import (
	"encoding/binary"
	"image"
	"image/color"
)

// RoomPixels is the size of a room in pixels: 64x64 tiles of 8x8.
const RoomPixels = 512

// Scene is the drawable state of one loaded room or area: its BG tilemaps, the BG tiles and the palette. It's built
// once and never changed, so it can be drawn from any number of goroutines; what changes on top of it (map16 and
// manipulable objects, sprites) is drawn over it.
type Scene struct {
	// W and H are the size of the tilemaps in 8x8 tiles: 64x64 for a room or a small area, 128x128 for a large area:
	W, H int
	// BG are the tilemaps (vhopppcc cccccccc), W*H words each. A room's are WRAM's $7E2000 and $7E4000, which are the
	// PPU's BG2 and BG1 (zelda3's dung_bg2 and dung_bg1; the map calls them BG1 and BG2). An area's BG[1] is its
	// map16 array ($7E2000, the PPU's BG2) expanded, and BG[0] nil:
	BG [2][]uint16
	// Chr is the BG 4bpp tiles, from VRAM word $2000:
	Chr   []byte
	CGRAM [0x100]uint16
	// Effect is the room's BG2 effect ($0414): 0 none, 3 BG2 drawn over BG1, 4 and 7 BG2 on the subscreen, averaged
	// with (4) or added to (7) the main screen. The overworld has none yet:
	Effect uint8
	// Map16 is an area's map16 array ($7E2000, 64 wide) and Defs the map16 tiles' map8 words, which BG[1] is expanded
	// from; nil for a room:
	Map16 []uint16
	Defs  []uint16
	// Origin is where tile (0, 0) is in the overworld's coordinates, for an area; Wrap is set for a room, whose
	// tilemaps repeat every 512 pixels as the PPU's do, so that any underworld scroll shows the room:
	Origin image.Point
	Wrap   bool
	// Manip are a room's manipulable objects as it loaded (see SetManip):
	Manip []ManipBase
	// Room is a room's number, and FullSize how the camera scrolls in each of its quadrants (see Room.FullSize):
	Room     uint16
	FullSize [4]uint8
	// LightsOut is whether the room is dark (dung_want_lights_out, $7EC005, bit 0 of its header's first byte, as the
	// room load leaves it): the game subtracts the fixed colour from it, or the lamp's cone on BG1 where that is
	// opaque (see the spectate package's dark screens):
	LightsOut bool
	// LitTorches is the number of torches the room lights as it loads (dung_num_lit_torches, $7E045A), which light a
	// dark room:
	LitTorches uint8

	// An area's overlay (the forest's canopy, fog, rain, clouds, the pyramid's sky; Overworld_LoadOverlays2): its BG1
	// tilemap, 64x64 tiles (overlayTiles) repeating every 512 pixels as the PPU's tilemap does, expanded from the
	// quadrant of the map16 array at $7E4000 that LoadOverworldOverlay fills. OverlayOn is whether the game shows it
	// (BG1 on the subscreen, TS), and OverlayMath its color math (CGADSUB). The map doesn't draw it; the spectator's
	// views do:
	Overlay     []uint16
	OverlayOn   bool
	OverlayMath uint8
	// OverlayIndex is the overlay's number ($8C):
	OverlayIndex uint8
	// Area is an area's number ($8A):
	Area uint8
	// PalKept are, for an area, the groups of its BG palette (PalAux1...) that its load leaves as they were: the
	// game's Overworld_LoadPalettes skips a selector whose entry in the area's palette set is negative, so those
	// colours are the ones of the last area that set them (the desert's sand stays in the area east of it). CGRAM has
	// them as the loader's emulator had them; CarryPalette puts a player's in:
	PalKept uint8
	// FixedColor is the fixed colour (COLDATA, from $9C-$9E) as BGR555: the subscreen's colour where none of its
	// layers is opaque:
	FixedColor uint16

	// AnimChr are Chr as each of the 3 frames of the animated BG tiles (water, lava, torches, ...) shows it, which the
	// game uploads to VRAM in turn every AnimPeriod frames; nil if the scene has none. Views draw with them, the map
	// with Chr:
	AnimChr    [3][]byte
	AnimPeriod int

	// PegChr are, for a room that shows the crystal pegs, its tiles (Chr, or each of AnimChr) with the pegs swapped as
	// the crystal switches' other state shows them: the game copies the raised and lowered pegs' tiles from WRAM
	// ($7EB340, built by LoadAuxiliaryWRAMGraphics) to VRAM word $3D00 in the order the state ($7EC172 bit 0) says
	// (RecoverPegGFXFromMapping), and a room loads with state 0's. nil if the room has no pegs:
	PegChr [3][]byte

	// Objects are the OAM entries of a room's objects (see readRoomObjects), front to back, and ObjChr the OBJ chrs
	// of the room or area (name tables 0 and 1, $000-$1FF, with its sprite sheets in name table 1); loaded by a Loader
	// only:
	Objects []ObjectSprite
	ObjChr  []byte

	// Shutters are the tilemap words of a room's shutters closed and open, where they differ (see SetShutters);
	// loaded by a Loader only:
	Shutters []ShutterTile
	// Torches are the lit tiles of a room's lightable torches that it loads unlit (see SetTorches); loaded by a Loader
	// only:
	Torches []*TorchTiles

	// Holes are the tilemap words each room overlay the room's tags draw changes (star tiles' and floor switches'
	// holes; see readHoles), and StarTiles whether its switches swap the star tiles' chrs (StarChr); loaded by a
	// Loader only:
	Holes     map[uint8][]HoleTile
	StarTiles bool
}

// coldata returns the colour the game's COLDATA shadows ($9C-$9E) hold, as BGR555: each byte sets the intensity in
// its low 5 bits for the channels of bits 5 (red), 6 (green) and 7 (blue).
func coldata(b []byte) (c uint16) {
	var rgb [3]uint16
	for _, v := range b {
		for k := 0; k < 3; k++ {
			if v&(0x20<<k) != 0 {
				rgb[k] = uint16(v & 0x1F)
			}
		}
	}
	return rgb[0] | rgb[1]<<5 | rgb[2]<<10
}

// readRoomScene reads the room the emulator loaded.
func (e *emu) readRoomScene() *Scene {
	w := e.sys.WRAM[:]
	s := &Scene{W: 64, H: 64, Effect: w[0x0414], Wrap: true}
	s.BG[0], s.BG[1] = make([]uint16, 0x1000), make([]uint16, 0x1000)
	for i := range s.BG[0] {
		s.BG[0][i] = binary.LittleEndian.Uint16(w[0x2000+i*2:])
		s.BG[1][i] = binary.LittleEndian.Uint16(w[0x4000+i*2:])
	}
	// the palette the room fades in to ($7EC300), as $7EC500 is still faded out to black after Module06:
	for i := range s.CGRAM {
		s.CGRAM[i] = binary.LittleEndian.Uint16(w[0xC300+i*2:])
	}
	// BG1 and BG2's tiles are at VRAM word $2000 in the underworld (the game sets BG12NBA to $22 in startup code the
	// emulator doesn't run):
	s.Chr = append([]byte(nil), e.ppu.VRAM[0x4000:]...)
	s.Manip = e.readManip()
	s.FixedColor = coldata(w[0x9C:0x9F])
	s.Room = e.wram16(0xA0)
	s.FullSize = e.readRoomData(s.Room).fullSize()
	s.LightsOut = w[0xC005] != 0
	s.LitTorches = w[0x045A]
	e.readAnimatedTiles(s)
	e.readPegs(s)
	return s
}

// the crystal pegs' tiles: 8 chrs at VRAM word $3D00, copied from 2 of 4 groups of 4 at $7EB340 (see Scene.PegChr):
const (
	pegChr      = 0x1D0
	pegChrCount = 8
	pegWRAM     = 0xB340
	pegGroup    = 0x80
)

// readPegs makes s.PegChr if the room shows the pegs' tiles.
func (e *emu) readPegs(s *Scene) {
	uses := false
	for _, bg := range s.BG {
		for _, z := range bg {
			if c := z & 0x3FF; c >= pegChr && c < pegChr+pegChrCount {
				uses = true
				break
			}
		}
	}
	if !uses {
		return
	}
	w := e.sys.WRAM[:]
	// state 1: the 4th group, then the 1st (state 0's are the 1st, then the 4th):
	var swapped [pegChrCount * 32]byte
	copy(swapped[:], w[pegWRAM+3*pegGroup:pegWRAM+4*pegGroup])
	copy(swapped[pegGroup:], w[pegWRAM:pegWRAM+pegGroup])
	o := pegChr * 32
	for k := range s.PegChr {
		src := s.Chr
		if s.AnimChr[k] != nil {
			src = s.AnimChr[k]
		} else if k > 0 {
			break
		}
		if o+len(swapped) > len(src) {
			return
		}
		c := append([]byte(nil), src...)
		copy(c[o:], swapped[:])
		s.PegChr[k] = c
	}
}

// readAreaScene reads the area the emulator loaded, size pixels square, expanding its map16 array through defs.
func (e *emu) readAreaScene(area uint8, size int, defs []uint16) *Scene {
	w := e.sys.WRAM[:]
	n := size / 8
	ox, oy := AreaOrigin(area)
	s := &Scene{W: n, H: n, Map16: make([]uint16, 0x1000), Defs: defs, Origin: image.Pt(int(ox), int(oy)), Area: area,
		FixedColor: coldata(w[0x9C:0x9F])}
	for i := range s.Map16 {
		s.Map16[i] = binary.LittleEndian.Uint16(w[0x2000+i*2:])
	}
	for i := range s.CGRAM {
		s.CGRAM[i] = binary.LittleEndian.Uint16(w[0xC300+i*2:])
	}
	s.Chr = append([]byte(nil), e.ppu.VRAM[0x4000:]...)
	s.PalKept = (PalAux1 | PalAux2 | PalAux3) &^ e.palSet
	e.readAnimatedTiles(s)
	s.BG[1] = expandMap16(s.Map16, defs, n)
	// the overlay, if the area has one: BG1's 64x64 tilemap as the game uploaded it (see captureOverlayUpload).
	// LoadOverworldOverlay decompresses one quadrant (32x32 map16 tiles, 512 pixels square) into the top left of
	// $7E4000 and fills BG1's tilemap with it, but the module overwrites part of $7E4000 before it ends (the top
	// map16 row of the pyramid's sky), so the map16 there is only used if the upload wasn't seen:
	if w[0x1D]&1 != 0 {
		ov := e.overlayUpload
		if ov == nil {
			m16 := make([]uint16, 0x1000)
			for i := range m16 {
				m16[i] = binary.LittleEndian.Uint16(w[0x4000+i*2:])
			}
			ov = expandMap16(m16, defs, overlayTiles)
		}
		s.Overlay, s.OverlayOn, s.OverlayMath, s.OverlayIndex = ov, true, w[0x9A], w[0x8C]
	}
	return s
}

// animatedTilesSize is the size of a frame of the animated BG tiles: 32 tiles, which NMI_DoUpdates uploads from
// WRAM ($0ADC, $7EA680 plus $400 per frame) to VRAM ($0134: word $3B00 in the underworld, $3C00 in the overworld):
const (
	animatedTilesSize = 0x400
	animatedTilesWRAM = 0xA680
)

// readAnimatedTiles reads the frames of the animated BG tiles the loaded room or area has into s.AnimChr.
// Graphics_IncrementalVRAMUpload's caller (misc.c's) advances the frame every 9 game frames, or every $17 for the
// overlays $B5 and $BC ($8C).
func (e *emu) readAnimatedTiles(s *Scene) {
	w := e.sys.WRAM[:]
	vram := int(e.wram16(0x0134))
	if vram != 0x3B00 && vram != 0x3C00 {
		return
	}
	o := (vram - 0x2000) * 2
	if o+animatedTilesSize > len(s.Chr) {
		return
	}
	for k := range s.AnimChr {
		c := append([]byte(nil), s.Chr...)
		copy(c[o:o+animatedTilesSize], w[animatedTilesWRAM+k*animatedTilesSize:])
		s.AnimChr[k] = c
	}
	s.AnimPeriod = 9
	if ov := w[0x8C]; ov == 0xB5 || ov == 0xBC {
		s.AnimPeriod = 0x17
	}
}

// chrAt returns the BG tiles as game frame n shows them.
func (s *Scene) chrAt(n int) []byte {
	return s.chrFor(n, 0)
}

// chrFor returns the BG tiles as game frame n shows them with the crystal switches in state crystal ($7EC172).
func (s *Scene) chrFor(n int, crystal uint8) []byte {
	pegs := crystal&1 != 0 && s.PegChr[0] != nil
	if s.AnimChr[0] == nil || s.AnimPeriod <= 0 || n < 0 {
		if pegs {
			return s.PegChr[0]
		}
		return s.Chr
	}
	k := n / s.AnimPeriod % len(s.AnimChr)
	if pegs {
		return s.PegChr[k]
	}
	return s.AnimChr[k]
}

// Bounds is the rectangle a room or area covers in the underworld's or the overworld's coordinates.
func (s *Scene) Bounds() image.Rectangle {
	if s.Wrap {
		o := image.Pt(int(s.Room&0x0F)*RoomPixels, int(s.Room>>4)*RoomPixels)
		return image.Rectangle{Min: o, Max: o.Add(image.Pt(RoomPixels, RoomPixels))}
	}
	return image.Rectangle{Min: s.Origin, Max: s.Origin.Add(image.Pt(s.W*8, s.H*8))}
}

// overlayTiles is the width and height of an area's overlay in 8x8 tiles: BG1's tilemap, 512 pixels square:
const overlayTiles = 64

// OverlayScroll returns BG1's scroll, which the overlay is drawn with, for BG2's scroll (x, y) in an area, for players
// whose client doesn't send BG1's scroll. In most areas with an overlay it moves by part of BG2's movement since the area
// loaded, so it's taken to be BG2's. In the pyramid's area ($5B, and $1B) the game sets it from BG2's when the area
// loads and moves it by half of BG2's movement after, kept between $600 and $6C0 vertically, which comes to the same
// as Overworld_SetFixedColAndScroll's formula for any BG2 scroll. Under the bridge ($80's overlay $94, the bridge's
// shadow), Overworld_LoadOverlays2 puts BG1 $100 pixels below BG2:
func (s *Scene) OverlayScroll(x, y int) (bx, by int) {
	if !s.Wrap && s.OverlayIndex == 0x94 {
		return x, y + 0x100
	}
	if s.Wrap || s.Area&0x3F != 0x1B || s.Area >= 0x80 {
		return x, y
	}
	bx = x - int(int16(uint16(x)-0x778)>>1)
	if a := uint16(y); a >= 0x6C0 {
		if a = (a - 0x600) & 0x3FF; a < 0x180 {
			by = int(a>>1 | 0x600)
		} else {
			by = 0x6C0
		}
	} else {
		by = int((a&0xFF)>>1 | 0x600)
	}
	return
}

// expandMap16 expands a map16 array (64 wide) to the n x n map8 tilemap it covers.
func expandMap16(map16, defs []uint16, n int) []uint16 {
	tiles := make([]uint16, n*n)
	for row := 0; row < n/2; row++ {
		for col := 0; col < n/2; col++ {
			m := int(map16[row*64+col])
			for k := 0; k < 4; k++ {
				tiles[(row*2+k>>1)*n+col*2+k&1] = defs[(m*4+k)&0x3FFF]
			}
		}
	}
	return tiles
}

func bgr15(c uint16) color.NRGBA {
	r, g, b := c&0x1F, c>>5&0x1F, c>>10&0x1F
	return color.NRGBA{R: uint8(r<<3 | r>>2), G: uint8(g<<3 | g>>2), B: uint8(b<<3 | b>>2), A: 0xFF}
}

// Plane is a layer drawn to palette indices, 0 where transparent.
type Plane struct {
	W, H int
	Pix  []uint8
}

func NewPlane(w, h int) *Plane {
	return &Plane{W: w, H: h, Pix: make([]uint8, w*h)}
}

// Clear makes the plane transparent.
func (p *Plane) Clear() { clear(p.Pix) }

// DrawTile draws the 8x8 tile of the tilemap word (vhopppcc cccccccc) with its top left at (x, y), clipped to the
// plane. chr is 4bpp tiles; a tile past its end isn't drawn.
func (p *Plane) DrawTile(x, y int, word uint16, chr []byte) {
	if x <= -8 || y <= -8 || x >= p.W || y >= p.H {
		return
	}
	base := int(word&0x03FF) << 5
	if base+32 > len(chr) {
		return
	}
	pal := uint8(word>>10&7) << 4
	for ty := 0; ty < 8; ty++ {
		fy := ty
		if word&0x8000 != 0 {
			fy = 7 - ty
		}
		py := y + fy
		if py < 0 || py >= p.H {
			continue
		}
		p0, p1 := chr[base+ty*2], chr[base+ty*2+1]
		p2, p3 := chr[base+16+ty*2], chr[base+16+ty*2+1]
		row := py * p.W
		for tx := 0; tx < 8; tx++ {
			i := (p0>>tx)&1 | ((p1>>tx)&1)<<1 | ((p2>>tx)&1)<<2 | ((p3>>tx)&1)<<3
			if i == 0 {
				continue
			}
			fx := 7 - tx
			if word&0x4000 != 0 {
				fx = tx
			}
			if px := x + fx; px >= 0 && px < p.W {
				p.Pix[row+px] = pal | i
			}
		}
	}
}

// drawTilemap draws the tiles of priority prio of a tilemap w tiles wide, with tile (0, 0) at (x0, y0).
func (p *Plane) drawTilemap(tiles []uint16, w int, chr []byte, prio bool, x0, y0 int) {
	for t, z := range tiles {
		if (z&0x2000 != 0) != prio {
			continue
		}
		p.DrawTile(x0+(t%w)<<3, y0+(t/w)<<3, z, chr)
	}
}

// Layers are a scene's BGs drawn by priority, each a transparent plane.
type Layers struct {
	BG1Lo, BG1Hi, BG2Lo, BG2Hi *Plane
	// Frame is the game frame a view's screen shows, which picks the frame of the animated BG tiles (see
	// Scene.AnimChr):
	Frame int
	// Crystal is the crystal switches' state ($7EC172) the screen shows the pegs in (see Scene.PegChr):
	Crystal uint8
	// Star is whether the star tiles' two chrs are swapped ($04BC = 1) in a room that has them (Scene.StarTiles):
	Star bool
}

// Clear makes the planes transparent.
func (l *Layers) Clear() {
	for _, p := range []*Plane{l.BG1Lo, l.BG1Hi, l.BG2Lo, l.BG2Hi} {
		p.Clear()
	}
}

// drawLayers draws the whole scene into its four planes.
func (s *Scene) drawLayers() *Layers {
	w, h := s.W*8, s.H*8
	l := &Layers{BG1Lo: NewPlane(w, h), BG1Hi: NewPlane(w, h), BG2Lo: NewPlane(w, h), BG2Hi: NewPlane(w, h)}
	if s.BG[0] != nil {
		l.BG1Lo.drawTilemap(s.BG[0], s.W, s.Chr, false, 0, 0)
		l.BG1Hi.drawTilemap(s.BG[0], s.W, s.Chr, true, 0, 0)
	}
	if s.BG[1] != nil {
		l.BG2Lo.drawTilemap(s.BG[1], s.W, s.Chr, false, 0, 0)
		l.BG2Hi.drawTilemap(s.BG[1], s.W, s.Chr, true, 0, 0)
	}
	return l
}

// order returns the planes of the main screen and the subscreen front to back for a BG2 effect: BG1 over BG2 by
// priority, except that effect 3 puts BG2 over BG1, and effects 4 and 7 put BG2 on the subscreen.
func (l *Layers) order(effect uint8) (main, sub []*Plane) {
	switch effect {
	case 4, 7:
		return []*Plane{l.BG1Hi, l.BG1Lo}, []*Plane{l.BG2Hi, l.BG2Lo}
	case 3:
		// as the map has always drawn it, low priority in front of high within each BG:
		return []*Plane{l.BG2Lo, l.BG2Hi, l.BG1Lo, l.BG1Hi}, nil
	default:
		return []*Plane{l.BG1Hi, l.BG2Hi, l.BG1Lo, l.BG2Lo}, nil
	}
}

// compose draws the layers into dst at (x0, y0): each pixel is the first opaque plane of the main screen, else the
// backdrop (CGRAM 0), with the subscreen averaged (effect 4) or added (effect 7) where it's opaque.
func (l *Layers) compose(dst *image.NRGBA, x0, y0 int, cgram *[0x100]uint16, effect uint8) {
	var pal [0x100]color.NRGBA
	for i, c := range cgram {
		pal[i] = bgr15(c)
	}
	main, sub := l.order(effect)
	w, h := l.BG1Lo.W, l.BG1Lo.H
	for y := 0; y < h; y++ {
		o := dst.PixOffset(x0, y0+y)
		for x := 0; x < w; x++ {
			i := y*w + x
			c := pal[firstOpaque(main, i)]
			if sub != nil {
				if s := firstOpaque(sub, i); s != 0 {
					d := pal[s]
					if effect == 4 {
						c.R, c.G, c.B = uint8((int(c.R)+int(d.R))/2), uint8((int(c.G)+int(d.G))/2), uint8((int(c.B)+int(d.B))/2)
					} else {
						c.R, c.G, c.B = sat(int(c.R)+int(d.R)), sat(int(c.G)+int(d.G)), sat(int(c.B)+int(d.B))
					}
				}
			}
			dst.Pix[o+0], dst.Pix[o+1], dst.Pix[o+2], dst.Pix[o+3] = c.R, c.G, c.B, 0xFF
			o += 4
		}
	}
}

// firstOpaque returns the palette index of pixel i of the first plane where it's opaque, or 0.
func firstOpaque(planes []*Plane, i int) uint8 {
	for _, p := range planes {
		if c := p.Pix[i]; c != 0 {
			return c
		}
	}
	return 0
}

// render draws the whole scene into dst at (x0, y0).
func (s *Scene) render(dst *image.NRGBA, x0, y0 int) {
	s.drawLayers().compose(dst, x0, y0, &s.CGRAM, s.Effect)
}

// renderImage draws the whole scene into a new image.
func (s *Scene) renderImage() *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, s.W*8, s.H*8))
	s.render(img, 0, 0)
	return img
}

// ViewWidth and ViewHeight are the size of the SNES screen.
const (
	ViewWidth  = 256
	ViewHeight = 224
)

// NewViewLayers makes the four planes of a screen.
func NewViewLayers() *Layers {
	return &Layers{
		BG1Lo: NewPlane(ViewWidth, ViewHeight), BG1Hi: NewPlane(ViewWidth, ViewHeight),
		BG2Lo: NewPlane(ViewWidth, ViewHeight), BG2Hi: NewPlane(ViewWidth, ViewHeight),
	}
}

// Overlay is tilemap words drawn instead of a scene's, by BG (0 BG1, 1 BG2) and tile index; nil draws the scene.
type Overlay [2]map[int]uint16

// DrawView draws the scene's BGs as a screen scrolled to (x, y) shows them into l's planes, which it clears first.
// (x, y) is BG2's scroll ($E2, $E8, in world coordinates): a room repeats every 512 pixels as the PPU's tilemaps do,
// and what's outside an area is left transparent. ov's words are drawn instead of the scene's where it has them. An
// area's overlay is drawn with BG1 scrolled the same; see DrawViewBG1 for another scroll.
func (s *Scene) DrawView(l *Layers, x, y int, ov *Overlay) {
	s.DrawViewBG1(l, x, y, x, y, ov)
}

// DrawViewBG1 is DrawView with the PPU's BG1 scrolled to (bx, by): a room's BG1 ($7E4000), or an area's overlay (see
// OverlayScroll).
func (s *Scene) DrawViewBG1(l *Layers, x, y, bx, by int, ov *Overlay) {
	l.Clear()
	s.drawTilemaps(l, x, y, bx, by, ov, s.Wrap)
	s.DrawOverlay(l, bx, by)
}

// DrawViewClipped draws the scene's BGs as a screen scrolled to (x, y) shows them into l's planes over what they
// have, only within the scene's Bounds (a room doesn't repeat), and without an area's overlay: for a screen that
// shows two rooms or areas at once, while it scrolls from one to the other.
func (s *Scene) DrawViewClipped(l *Layers, x, y int, ov *Overlay) {
	s.drawTilemaps(l, x, y, x, y, ov, false)
}

// DrawOverlay draws an area's overlay into l's BG1 planes over what they have, with BG1 scrolled to (bx, by).
func (s *Scene) DrawOverlay(l *Layers, bx, by int) {
	if s.BG[0] == nil && s.OverlayOn {
		s.drawViewBG(l.BG1Lo, l.BG1Hi, s.Overlay, overlayTiles, overlayTiles, true, s.Origin, bx, by, nil, 0, l)
	}
}

// drawTilemaps draws the scene's own BGs, repeating every 512 pixels if wrap, else within its Bounds, with a room's
// BG1 (the PPU's, BG[1]) scrolled to (bx, by).
func (s *Scene) drawTilemaps(l *Layers, x, y, bx, by int, ov *Overlay, wrap bool) {
	org := s.Origin
	if !wrap {
		org = s.Bounds().Min
	}
	x1, y1 := x, y
	if s.Wrap {
		x1, y1 = bx, by
	}
	s.drawViewBG(l.BG2Lo, l.BG2Hi, s.BG[1], s.W, s.H, wrap, org, x1, y1, ov, 1, l)
	if s.BG[0] != nil {
		s.drawViewBG(l.BG1Lo, l.BG1Hi, s.BG[0], s.W, s.H, wrap, org, x, y, ov, 0, l)
	}
}

// drawViewBG draws a tilemap w x h tiles wide with its tile (0, 0) at org, repeating if wrap, as a screen scrolled
// to (x, y) shows it at the game frame and crystal switch state of l, into the planes of its two priorities; ov's words
// for BG bg are drawn instead of the tilemap's.
func (s *Scene) drawViewBG(lo, hi *Plane, tiles []uint16, w, h int, wrap bool, org image.Point, x, y int, ov *Overlay, bg int, l *Layers) {
	if tiles == nil {
		return
	}
	chr := s.chrFor(l.Frame, l.Crystal)
	star := l.Star && s.StarTiles
	lx, ly := x-org.X, y-org.Y
	c0, r0 := floorDiv(lx, 8), floorDiv(ly, 8)
	for r := r0; r*8-ly < lo.H; r++ {
		for c := c0; c*8-lx < lo.W; c++ {
			tc, tr := c, r
			if wrap {
				tc, tr = mod(c, w), mod(r, h)
			} else if c < 0 || r < 0 || c >= w || r >= h {
				continue
			}
			t := tr*w + tc
			z := tiles[t]
			if ov != nil && ov[bg] != nil {
				if o, ok := ov[bg][t]; ok {
					z = o
				}
			}
			if star {
				// the star tiles' two chrs swapped, as Dungeon_RestoreStarTileChr swaps them in VRAM:
				if n := z & 0x3FF; n == StarChr || n == StarChr+1 {
					z ^= StarChr ^ (StarChr + 1)
				}
			}
			p := lo
			if z&0x2000 != 0 {
				p = hi
			}
			p.DrawTile(c*8-lx, r*8-ly, z, chr)
		}
	}
}

func floorDiv(a, b int) int {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

func mod(a, b int) int {
	m := a % b
	if m < 0 {
		m += b
	}
	return m
}

// Compose draws the layers into dst at (x0, y0) the way the map does (see compose), with the scene's palette and
// effect.
func (s *Scene) Compose(l *Layers, dst *image.NRGBA, x0, y0 int) {
	l.compose(dst, x0, y0, &s.CGRAM, s.Effect)
}

func sat(v int) uint8 {
	if v > 0xFF {
		return 0xFF
	}
	return uint8(v)
}

// CenteredCamera returns the scroll of a screen centered on Link at (x, y) (his coordinates, $22 and $20), kept within
// the bounds the game keeps the camera in: in an area, its scroll limits; in a room, the quadrant Link is in, or the
// whole room where the room's layout lets the screen scroll over it (Dungeon_AdjustForRoomLayout).
func (s *Scene) CenteredCamera(x, y int) (cx, cy int) {
	cx, cy = x+8-ViewWidth/2, y+12-ViewHeight/2
	if !s.Wrap {
		big := 0
		if s.W > 64 {
			big = 1
		}
		ox, oy := s.Origin.X, s.Origin.Y
		return clampInt(cx, ox, ox+int(scrollLimitX[big])), clampInt(cy, oy, oy+int(scrollLimitY[big]))
	}
	rx, ry := int(s.Room&0x0F)*RoomPixels, int(s.Room>>4&0x0F)*RoomPixels
	qx, qy := 0, 0
	if x-rx >= RoomPixels/2 {
		qx = 1
	}
	if y-ry >= RoomPixels/2 {
		qy = 1
	}
	full := s.FullSize[qy*2+qx]
	if full&1 != 0 {
		cx = clampInt(cx, rx, rx+RoomPixels-ViewWidth)
	} else {
		cx = rx + qx*RoomPixels/2
	}
	if full&2 != 0 {
		cy = clampInt(cy, ry, ry+RoomPixels-ViewHeight)
	} else {
		q := ry + qy*RoomPixels/2
		cy = clampInt(cy, q, q+RoomPixels/2-ViewHeight)
	}
	return
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
