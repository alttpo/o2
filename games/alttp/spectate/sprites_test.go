package spectate

import (
	"encoding/binary"
	"o2/games/alttp/underworldmap"
	"os"
	"testing"
	"time"
)

// testFact is a Link fact whose tile n is all colour (n % 15) + 1, except that tile n's top left pixel is colour 15
// and its other pixels of the top row are colour 1, so flips show.
func testFact() []byte {
	f := make([]byte, 0x400*32)
	for n := 0; n < 0x400; n++ {
		c := uint8(n%15 + 1)
		t := f[n*32:]
		for row := 0; row < 8; row++ {
			for col := 0; col < 8; col++ {
				v := c
				if row == 0 {
					v = 1
					if col == 0 {
						v = 15
					}
				}
				bit := 7 - col
				for plane := 0; plane < 4; plane++ {
					if v&(1<<plane) != 0 {
						o := []int{row * 2, row*2 + 1, 16 + row*2, 16 + row*2 + 1}[plane]
						t[o] |= 1 << bit
					}
				}
			}
		}
	}
	return f
}

// testSprites gives p a Link of a 16x16 body at (x, y) on its screen, with chrs $00..$11 bound to fact tiles $10..,
// palette 7 and priority prio, and its palette 7 colour k = $0400 * k.
func testSprites(p *PlayerSnapshot, x, y uint8, prio uint8, now time.Time) {
	p.Sprites = []Sprite{{B: [5]uint8{x, y, 0x00, 0x0E | prio<<4, 0x02}}}
	p.SpritesAt, p.SpritesXOffs, p.SpritesYOffs = now, p.XOffs, p.YOffs
	for _, c := range []int{0x00, 0x01, 0x10, 0x11} {
		p.Chrs[c] = Chr{OK: true, Fact: factLink, Tile: uint16(0x10 + c)}
	}
	p.LinkFact = testFact()
	for k := range p.Palettes[7] {
		p.Palettes[7][k] = uint16(k) * 0x0400
	}
	p.PalMask = 0x80
}

func spriteAt(sp *spritePlane, x, y int) uint32 { return sp[y*underworldmap.ViewWidth+x] }

func TestDrawSprites(t *testing.T) {
	now := time.Now()
	var cgram [0x100]uint16
	r := testRoster(now)
	p := r.Player("house")
	testSprites(p, 0x50, 0x58, 2, now)
	var sp spritePlane
	sp.drawPlayers(r, p, int(p.XOffs), int(p.YOffs), &cgram, nil, now)
	// tile $10 at the top left, its pixel (0,0) colour 15, then colour 1 along the top row; tile $11 to its right,
	// tiles $20 and $21 below (chrs $10, $11):
	want := func(x, y int, colour uint16) {
		t.Helper()
		got := spriteAt(&sp, x, y)
		if got == 0 || uint16(got)&0x7FFF != colour*0x0400 || (got>>spritePrioShift)&3 != 2 || got&spriteMath == 0 {
			t.Errorf("(%d,%d) = %08x; want colour %d at priority 2", x, y, got, colour)
		}
	}
	want(0x50, 0x58, 15)
	want(0x51, 0x58, 1)
	want(0x50, 0x59, 0x10%15+1)
	want(0x58, 0x59, 0x11%15+1)
	want(0x50, 0x61, 0x20%15+1)
	want(0x5F, 0x67, 0x21%15+1)
	if spriteAt(&sp, 0x60, 0x58) != 0 || spriteAt(&sp, 0x4F, 0x58) != 0 {
		t.Errorf("drawn outside its 16x16")
	}

	// flipped horizontally, tile $11 is on the left, mirrored, and the top left pixel of tile $10 is at the right:
	p.Sprites[0].B[3] |= 0x40
	sp.drawPlayers(r, p, int(p.XOffs), int(p.YOffs), &cgram, nil, now)
	want(0x5F, 0x58, 15)
	want(0x50, 0x59, 0x11%15+1)

	// placed with the offsets the sprites came with, relative to the camera:
	sp.drawPlayers(r, p, int(p.XOffs)+0x10, int(p.YOffs)-0x08, &cgram, nil, now)
	want(0x4F, 0x60, 15)

	// another player in the same room is drawn behind the viewed one, one elsewhere or stale isn't:
	o := r.Player("field")
	testSprites(o, 0x50, 0x58, 3, now)
	o.XOffs, o.YOffs, o.SpritesXOffs, o.SpritesYOffs = p.XOffs, p.YOffs, p.XOffs, p.YOffs
	sp.drawPlayers(r, p, int(p.XOffs), int(p.YOffs), &cgram, nil, now)
	if got := spriteAt(&sp, 0x52, 0x5A); (got>>spritePrioShift)&3 != 2 {
		t.Errorf("a player in another area was drawn: %08x", got)
	}
	o.Location = p.Location
	o.Sprites[0].B[0] = 0x58
	sp.drawPlayers(r, p, int(p.XOffs), int(p.YOffs), &cgram, nil, now)
	if got := spriteAt(&sp, 0x66, 0x5A); (got>>spritePrioShift)&3 != 3 {
		t.Errorf("the other player isn't drawn: %08x", got)
	}
	if got := spriteAt(&sp, 0x5A, 0x5A); (got>>spritePrioShift)&3 != 2 {
		t.Errorf("the other player is drawn over the viewed one: %08x", got)
	}
	o.SpritesAt = now.Add(-remoteSpritesStale)
	sp.drawPlayers(r, p, int(p.XOffs), int(p.YOffs), &cgram, nil, now)
	if got := spriteAt(&sp, 0x66, 0x5A); got != 0 {
		t.Errorf("stale sprites drawn: %08x", got)
	}
	// in a screen transition from elsewhere, drawn while fresh:
	o.Location, o.Module, o.SubModule, o.SpritesAt = 0x000018, 0x09, 0x01, now
	sp.drawPlayers(r, p, int(p.XOffs), int(p.YOffs), &cgram, nil, now)
	if got := spriteAt(&sp, 0x66, 0x5A); got == 0 {
		t.Errorf("a player in transition isn't drawn")
	}

	// unbound chrs come from the common table, in the palettes of the scene where the player sent none:
	common := make([]byte, CommonChrSize)
	copy(common[0x6C*32:], testFact()[0x05*32:0x06*32])
	cgram[0x80+2*16+6] = 0x1234
	p.Sprites = []Sprite{{B: [5]uint8{0x20, 0x30, 0x6C, 0x04, 0x00}}}
	sp.drawPlayers(r, p, int(p.XOffs), int(p.YOffs), &cgram, common, now)
	if got := spriteAt(&sp, 0x21, 0x31); uint16(got)&0x7FFF != 0x1234 || got&spriteMath != 0 {
		t.Errorf("common chr $6C drawn as %08x", got)
	}
	if got := spriteAt(&sp, 0x28, 0x31); got != 0 {
		t.Errorf("an 8x8 sprite drawn wider: %08x", got)
	}
}

// compose layers sprites and BGs in Mode 1's order (with BG1 and BG2 both on the main screen).
func TestCompose(t *testing.T) {
	var cgram [0x100]uint16
	cgram[0] = 0x0001
	cgram[1], cgram[2], cgram[3], cgram[4] = 0x0002, 0x0003, 0x0004, 0x0005
	l := underworldmap.NewViewLayers()
	var sp spritePlane
	pix := make([]byte, FramePixels)
	colour := func(i int) uint16 {
		r := pix[i*4] >> 3
		return uint16(r)
	}
	type px struct {
		b1l, b1h, b2l, b2h uint8
		sprite             int8 // priority, -1 none
	}
	// the layers of each pixel, and below the colour it shows (31 for the sprite):
	for k, c := range []px{
		{0, 0, 0, 0, -1},
		{1, 0, 0, 0, -1},
		{1, 0, 2, 0, -1},
		{0, 0, 2, 0, -1},
		{0, 0, 2, 3, -1},
		{1, 0, 0, 3, -1},
		{0, 4, 0, 3, -1},
		{0, 4, 0, 3, 3},
		{0, 4, 0, 0, 2},
		{1, 0, 0, 3, 2},
		{1, 0, 0, 0, 2},
		{1, 0, 0, 0, 1},
		{0, 0, 2, 0, 1},
		{0, 0, 0, 0, 0},
	} {
		l.BG1Lo.Pix[k], l.BG1Hi.Pix[k], l.BG2Lo.Pix[k], l.BG2Hi.Pix[k] = c.b1l, c.b1h, c.b2l, c.b2h
		if c.sprite >= 0 {
			sp[k] = spriteOpaque | uint32(c.sprite)<<spritePrioShift | 0x001F
		}
	}
	compose(pix, l, &sp, &cgram, screens{main: scrBG1 | scrBG2 | scrOBJ}, &LinearRamp)
	for k, c := range []uint16{1, 2, 2, 3, 4, 4, 5, 31, 5, 4, 31, 2, 3, 31} {
		if got := colour(k); got != c {
			t.Errorf("pixel %d: colour %d; want %d", k, got, c)
		}
	}
}

// A view draws the map16 changes of its player's area (the others' first, its player's last) and its player's
// revealed manipulable objects.
func TestOverlay(t *testing.T) {
	h := NewHub(testROM(t), nil)
	now := time.Now()
	r := testRoster(now)
	rd := benchRenderer(t, h, r, "field")
	field := r.Player("field")
	key := underworldmap.AreaKey(field.Area(), field.X, field.SRAM)
	scene, _, _ := h.loader.Scene(key, field.SRAM)
	// the map16 cell at the top left of the screen:
	lx, ly := int(field.XOffs)-scene.Origin.X, int(field.YOffs)-scene.Origin.Y
	pos := uint16(((ly/16)*64 + lx/16) * 2)
	at := (ly/16*2)*scene.W + lx/16*2
	other := r.Player("menu")
	other.Map16Loc, other.Map16 = field.Location, []Map16Entry{{pos, 0x0036}, {pos + 2, 0x0036}}
	field.Map16Loc, field.Map16 = field.Location, []Map16Entry{{pos, 0x0101}}
	rd.drawOverlay(scene, r, field)
	if got, want := rd.overlay[1][at], scene.Defs[0x0101*4]; got != want {
		t.Errorf("own change: $%04x; want $%04x", got, want)
	}
	if got, want := rd.overlay[1][at+2], scene.Defs[0x0036*4]; got != want {
		t.Errorf("another player's change: $%04x; want $%04x", got, want)
	}
	// a log of another area isn't drawn:
	other.Map16Loc = 0x2C
	rd.drawOverlay(scene, r, field)
	if _, ok := rd.overlay[1][at+2]; ok {
		t.Errorf("another area's change drawn")
	}

	// a revealed object in the house:
	house := r.Player("house")
	rd = benchRenderer(t, h, r, "house")
	room, _, _ := h.loader.Scene(underworldmap.RoomKey(house.Room(), uint8(house.DungeonEntrance), house.SRAM), house.SRAM)
	if len(room.Manip) == 0 {
		t.Skip("no manipulable objects in the house")
	}
	b := room.Manip[0]
	house.ManipRoom = house.Room()
	house.Manip = []underworldmap.ManipState{{Type: b.Type, ObjX: b.ObjX, Pos: b.Pos, Revealed: true}}
	rd.drawOverlay(room, r, house)
	if n := len(rd.overlay[0]) + len(rd.overlay[1]); n != 4 {
		t.Errorf("revealed object drew %d tiles", n)
	}
	house.ManipRoom = 0x0105
	rd.drawOverlay(room, r, house)
	if n := len(rd.overlay[0]) + len(rd.overlay[1]); n != 0 {
		t.Errorf("another room's object drew %d tiles", n)
	}
}

// An area's overlay is on the subscreen, and blends with the main screen's layers its color math names.
func TestComposeOverlay(t *testing.T) {
	var cgram [0x100]uint16
	cgram[0] = 0x0002 // backdrop: red 2
	cgram[1] = 0x000A // BG2: red 10
	cgram[2] = 0x0014 // overlay: red 20
	l := underworldmap.NewViewLayers()
	var sp spritePlane
	pix := make([]byte, FramePixels)
	red := func(i int) uint8 { return pix[i*4] >> 3 }
	// pixel 0 backdrop, 1 BG2, 2 a sprite of palette 7, 3 a sprite of palette 0; the overlay over all of them:
	l.BG2Lo.Pix[1] = 1
	sp[2] = spriteOpaque | spriteMath | 1<<spritePrioShift | 0x0004
	sp[3] = spriteOpaque | 1<<spritePrioShift | 0x0004
	for i := 0; i < 5; i++ {
		l.BG1Lo.Pix[i] = 2
	}
	// the forest's and the rain's: half of BG2, sprites and the backdrop added to the overlay:
	compose(pix, l, &sp, &cgram, screens{main: scrBG2 | scrOBJ, sub: scrBG1, math: 0x72}, &LinearRamp)
	for i, want := range []uint8{11, 15, 12, 4} {
		if got := red(i); got != want {
			t.Errorf("$72: pixel %d: red %d; want %d", i, got, want)
		}
	}
	// Death Mountain's: the overlay added to the backdrop only:
	compose(pix, l, &sp, &cgram, screens{main: scrBG2 | scrOBJ, sub: scrBG1, math: 0x20}, &LinearRamp)
	for i, want := range []uint8{22, 10, 4, 4} {
		if got := red(i); got != want {
			t.Errorf("$20: pixel %d: red %d; want %d", i, got, want)
		}
	}
}

// Unbound chrs a player sends that the game never changes after startup (arrows, the boomerang) are drawn from the
// common table, unlike unbound chrs of Link's, which the game uploads every frame.
func TestDrawStaticChrs(t *testing.T) {
	now := time.Now()
	var cgram [0x100]uint16
	for k := range cgram {
		cgram[k] = uint16(k)
	}
	common := make([]byte, CommonChrSize)
	copy(common, testFact()[:0x40*32])
	p := &PlayerSnapshot{Name: "p", InGame: true, Module: 0x07, Location: 0x010104, Updated: now, SpritesAt: now,
		Sprites: []Sprite{
			{B: [5]uint8{0x10, 0x10, 0x2A, 0x00, 0x00}},
			{B: [5]uint8{0x40, 0x10, 0x05, 0x00, 0x00}},
		}}
	var sp spritePlane
	sp.drawPlayer(p, 0, 0, &cgram, common)
	if spriteAt(&sp, 0x11, 0x11) == 0 {
		t.Error("the unbound static chr $2A isn't drawn")
	}
	if spriteAt(&sp, 0x41, 0x11) != 0 {
		t.Error("the unbound chr $05 of Link's is drawn")
	}
	for c, want := range map[uint16]bool{0x05: false, 0x1F: false, 0x20: false, 0x25: false, 0x26: true, 0x2F: true,
		0x35: false, 0x36: true, 0x3F: true, 0x40: false} {
		if IsStaticChr(c) != want {
			t.Errorf("IsStaticChr($%02x) = %v", c, !want)
		}
	}
}

// The rupees spin through their 3 frames for 14, 4, 6, 16, 6 and 8 frames, as the game cycles them.
func TestRupeeTiles(t *testing.T) {
	chrs := make([]byte, RupeeChrsSize)
	for f := 0; f < 3; f++ {
		chrs[f*64] = byte(f)
	}
	want := []int{}
	for _, s := range []struct{ n, f int }{{14, 0}, {4, 1}, {6, 2}, {16, 0}, {6, 1}, {8, 2}} {
		for i := 0; i < s.n; i++ {
			want = append(want, s.f)
		}
	}
	for n := -54; n < 108; n++ {
		w := want[(n+54)%54]
		if got := RupeeTiles(chrs, n); len(got) != 64 || int(got[0]) != w {
			t.Fatalf("frame %d: got %v, want frame %d", n, got[:1], w)
		}
	}
}

// A door or overworld randomizer's item on the floor: its OAM entries show chrs of a standing items' graphics slot
// (chr $EE in Spectacle Rock Cave, where the common sprite sheet has a water warp's), which the views draw from the
// item in the player's slots (DropSlots), and from the common chrs once the slot is empty. Skipped unless
// ALTTP_RANDO_ROM names a door or overworld randomizer ROM.
func TestDrawOAM_DropSlots(t *testing.T) {
	path := os.Getenv("ALTTP_RANDO_ROM")
	if path == "" {
		t.Skip("ALTTP_RANDO_ROM not set")
	}
	rom, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := underworldmap.FindDropGfxTables(rom); !ok {
		t.Skip("no standing items' graphics slots in the ROM")
	}
	h := NewHub(rom, nil)
	d := h.dropGfx()
	// the hammer in the underworld's slot 5, whose VRAM is chrs $EE-$EF and $FE-$FF; a narrow item's two 8x8
	// entries, as DrawPotItem draws them:
	p := &PlayerSnapshot{InGame: true, Location: 0x0100EA, OAMAt: time.Now(), PalMask: 0xFF,
		OAM: []Sprite{{B: [5]uint8{40, 40, 0xEE, 0x22, 0}}, {B: [5]uint8{40, 48, 0xFE, 0x22, 0}}}}
	p.DropSlots[5] = 0x09
	for k := range p.Palettes[1] {
		p.Palettes[1][k] = uint16(k)
	}
	want := map[uint16][]byte{}
	d.Chrs(p.DropSlots[:], true, func(c uint16, tile []byte) { want[c] = tile })
	// common chrs whose tiles are all colour 15, which the slot's chrs must not show:
	common := make([]byte, CommonChrSize)
	for i := range common {
		common[i] = 0xFF
	}
	var cgram [0x100]uint16
	check := func(name string, tile func(c uint16) []byte) {
		t.Helper()
		var sp spritePlane
		sp.drawOAM(p, 0, 0, &cgram, common, nil, nil, d)
		for _, e := range p.OAM {
			tl := tile(uint16(e.B[2]))
			for y := 0; y < 8; y++ {
				for x := 0; x < 8; x++ {
					bit := 7 - x
					v := uint32(tl[y*2]>>bit&1) | uint32(tl[y*2+1]>>bit&1)<<1 | uint32(tl[16+y*2]>>bit&1)<<2 |
						uint32(tl[16+y*2+1]>>bit&1)<<3
					px := sp[(int(e.B[1])+y)*underworldmap.ViewWidth+int(e.B[0])+x]
					got := uint32(0)
					if px&spriteOpaque != 0 {
						got = px & 0x7FFF
					}
					if got != v {
						t.Fatalf("%s: chr $%02x pixel (%d,%d): colour %d; want %d", name, e.B[2], x, y, got, v)
					}
				}
			}
		}
	}
	check("hammer", func(c uint16) []byte { return want[c] })
	p.DropSlots[5] = 0
	check("empty slot", func(c uint16) []byte { return common[int(c)*32 : int(c)*32+32] })
}

// A randomizer's shop's items: the second item's graphics, uploaded to !FREE_TILE + 32 words (OBJ chrs $1C8-$1C9 and
// $1D8-$1D9), show in place of the room's sprite sheets' chrs there; without them, the sheets' show.
func TestDrawOAM_ShopGfx(t *testing.T) {
	path := os.Getenv("ALTTP_RANDO_ROM")
	if path == "" {
		t.Skip("ALTTP_RANDO_ROM not set")
	}
	rom, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHub(rom, nil)
	d := h.dropGfx()
	if d == nil {
		t.Fatal("no shop item graphics in the ROM")
	}
	// a bow's graphics (StandingItemGraphicsOffsets' value for item $0B), as the shop's second item:
	tb, _ := underworldmap.FindShopGfxTables(rom)
	src := binary.LittleEndian.Uint16(rom[(tb.Offsets>>16&0x7F)<<15|tb.Offsets&0x7FFF+0x0B*2:])
	p := &PlayerSnapshot{InGame: true, Location: 0x010110, OAMAt: time.Now(), PalMask: 0xFF,
		OAM: []Sprite{{B: [5]uint8{40, 40, 0xC8, 0x23, 0}}, {B: [5]uint8{48, 40, 0xC9, 0x23, 0}},
			{B: [5]uint8{40, 48, 0xD8, 0x23, 0}}, {B: [5]uint8{48, 48, 0xD9, 0x23, 0}}}}
	p.ShopGfx[1], p.ShopGfx[underworldmap.ShopItemsMax+1] = src, tb.FreeTile+0x20
	for k := range p.Palettes[1] {
		p.Palettes[1][k] = uint16(k)
	}
	want := map[uint16][]byte{}
	d.Upload(src, tb.FreeTile+0x20, func(c uint16, tile []byte) { want[c] = tile })
	if len(want) != 4 || want[0x1C8] == nil || want[0x1D9] == nil {
		t.Fatalf("the upload's chrs %v; want $1C8-$1C9, $1D8-$1D9", want)
	}
	// sheets' chrs whose tiles are all colour 15, which the item's chrs must not show:
	objChr := make([]byte, 0x200*32)
	for i := range objChr {
		objChr[i] = 0xFF
	}
	var cgram [0x100]uint16
	check := func(name string, tile func(c uint16) []byte) {
		t.Helper()
		var sp spritePlane
		sp.drawOAM(p, 0, 0, &cgram, make([]byte, CommonChrSize), objChr, nil, d)
		for _, e := range p.OAM {
			tl := tile(0x100 | uint16(e.B[2]))
			for y := 0; y < 8; y++ {
				for x := 0; x < 8; x++ {
					bit := 7 - x
					v := uint32(tl[y*2]>>bit&1) | uint32(tl[y*2+1]>>bit&1)<<1 | uint32(tl[16+y*2]>>bit&1)<<2 |
						uint32(tl[16+y*2+1]>>bit&1)<<3
					px := sp[(int(e.B[1])+y)*underworldmap.ViewWidth+int(e.B[0])+x]
					got := uint32(0)
					if px&spriteOpaque != 0 {
						got = px & 0x7FFF
					}
					if got != v {
						t.Fatalf("%s: chr $1%02x pixel (%d,%d): colour %d; want %d", name, e.B[2], x, y, got, v)
					}
				}
			}
		}
	}
	check("bow", func(c uint16) []byte { return want[c] })
	p.ShopGfx = [2 * underworldmap.ShopItemsMax]uint16{}
	check("no shop", func(c uint16) []byte { return objChr[int(c)*32 : int(c)*32+32] })
}
