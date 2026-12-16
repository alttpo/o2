package spectate

import (
	"o2/games/alttp/underworldmap"
	"time"
)

// Sprite is one OAM entry of a player's sprite list: x, y, chr, attributes (vhoopppN), and (size << 1) | x bit 8.
type Sprite struct {
	B [5]uint8
}

// Chr is a player's chr bound to a tile of one of their facts (MsgSpriteChrs), or to a tile the player sent with
// it (Data, MsgSpriteTiles).
type Chr struct {
	OK   bool
	Fact uint8
	Tile uint16
	Data []byte
}

// facts a chr can be bound to:
const (
	factLink     = 0x00
	factFollower = 0x01
)

// Common sprite chr tables (CommonChrs), by where the player is: the chrs $40-$FF the game loads the same way
// everywhere but for the misc sheet ($40-$7F), which differs in the underworld and in each world.
const (
	CommonUnderworld = iota
	CommonLightWorld
	CommonDarkWorld
)

// CommonChrSize is the size of a common chr table: chrs $00-$FF, 4bpp. Of $00-$3F, only the static chrs
// (IsStaticChr) are drawn from it.
const CommonChrSize = 0x100 * 32

// IsStaticChr reports whether chr, of $00-$3F, keeps what the game loads at startup: $26-$2F and $36-$3F (arrows,
// the boomerang, ...). NMI_DoUpdates uploads the others every frame (Link, his items, the follower, the bird).
func IsStaticChr(chr uint16) bool {
	return chr < 0x40 && chr&0x0F >= 0x06 && chr >= 0x20
}

// remoteSpritesStale is how long a player's last sprites are drawn; the players' own rule (remotesprites.go):
const remoteSpritesStale = 250 * time.Millisecond

// oamStale is how long a player's last whole OAM table is drawn. An unchanged table (during a dialog, a received
// item's message, a telepathic tile: the game stops the sprites) is sent again only every 8 game frames (fulloam.go's
// fullOAMRefresh, 133 ms), which the game's lag frames (drawing a text box) and the SNES's and the network's delays
// stretch: with remoteSpritesStale the views drew the room's objects in their first poses and no Link between two
// of them, flickering. It stays well under a second, which a player that stopped sending (out of the game's modules,
// gone) is drawn for:
const oamStale = 600 * time.Millisecond

// isBadTimeToDraw is the players' rule for not drawing a player (remotesprites.go).
func isBadTimeToDraw(module, sub uint8) bool {
	if module <= 0x05 || module == 0x14 || module >= 0x1B {
		return true
	}
	return module == 0x0E && sub == 0x07
}

// isInScreenTransition is the game's Player.isInScreenTransition.
func isInScreenTransition(module, sub uint8) bool {
	return module == 0x09 && sub >= 0x01 || module == 0x07 && (sub == 0x02 || sub == 0x19)
}

// locationsEqual is alttpo's locations_equal: in the underworld, light and dark world don't matter.
func locationsEqual(a, b uint32) bool {
	if a == b {
		return true
	}
	return a&0x010000 != 0 && b&0x010000 != 0 && a&0xFFFF == b&0xFFFF
}

// A sprite pixel is its BGR15 colour, spriteOpaque, its priority (0-3) at spritePrioShift, and spriteMath for
// palettes 4-7, which take part in color math; 0 is transparent.
const (
	spriteOpaque    = 1 << 31
	spriteMath      = 1 << 30
	spritePrioShift = 28
)

// spritePlane is the sprites of a screen. As on the SNES, a sprite in front of another (earlier in OAM) hides it
// whatever their priorities, so all sprites go in one plane, each pixel keeping its sprite's priority.
type spritePlane [underworldmap.ViewWidth * underworldmap.ViewHeight]uint32

// drawPlayer draws a player's sprite list into sp, back to front, as their screen at camera (cx, cy) shows it. cgram
// gives the colours of palettes the player hasn't sent; common is the common chr table for unbound chrs.
func (sp *spritePlane) drawPlayer(p *PlayerSnapshot, cx, cy int, cgram *[0x100]uint16, common []byte) {
	pal := p.palettes(cgram)
	sp.drawList(p.Sprites, int(p.SpritesXOffs)-cx, int(p.SpritesYOffs)-cy, &pal,
		func(c uint16) []byte { return p.chrTile(c, common) })
}

// drawOAM draws a player's whole OAM table into sp, back to front, as their screen at camera (cx, cy) shows it: chrs
// $00-$3F as drawPlayer does, the rupees' chrs $0B and $1B (unless bound) from rupee (their tiles of the frame shown,
// RupeeTiles), $40-$FF from the common chr table, and name table 1 from the room's or area's own sprite sheets
// (objChr, Scene.ObjChr), but for the chrs of the items in the player's standing items' graphics slots (DropSlots),
// and of a randomizer's shop's items (ShopGfx), which drops draws (nil for a ROM without them). It reports whether it
// drew a rupee, which animates.
func (sp *spritePlane) drawOAM(p *PlayerSnapshot, cx, cy int, cgram *[0x100]uint16, common, objChr, rupee []byte, drops *underworldmap.DropGfx) (rupees bool) {
	pal := p.palettes(cgram)
	var dropChrs map[uint16][]byte
	if drops != nil {
		set := func(c uint16, tile []byte) {
			if dropChrs == nil {
				dropChrs = make(map[uint16][]byte)
			}
			dropChrs[c] = tile
		}
		const n = underworldmap.ShopItemsMax
		for k := 0; k < n; k++ {
			drops.Upload(p.ShopGfx[k], p.ShopGfx[n+k], set)
		}
		drops.Chrs(p.DropSlots[:], p.InUnderworld(), set)
	}
	sp.drawList(p.OAM, int(p.OAMXOffs)-cx, int(p.OAMYOffs)-cy, &pal, func(c uint16) []byte {
		if t, ok := dropChrs[c]; ok {
			return t
		}
		switch {
		case (c == rupeeTop || c == rupeeBottom) && !p.Chrs[c].OK:
			if len(rupee) < 64 {
				return nil
			}
			rupees = true
			if c == rupeeTop {
				return rupee[:32]
			}
			return rupee[32:64]
		case c < 0x100:
			return p.chrTile(c, common)
		case int(c)*32+32 <= len(objChr):
			return objChr[int(c)*32 : int(c)*32+32]
		}
		return nil
	})
	return
}

// The rupees' chrs, which NMI_DoUpdates uploads every frame from the 3 frames of their spin that
// LoadItemGFXIntoWRAM4BPPBuffer decompresses to $7EB280 (top halves, then bottom halves at $7EB2E0):
const (
	rupeeTop    = 0x0B
	rupeeBottom = 0x1B
	// RupeeChrsSize is the size of the rupees' chrs (SetRupeeChrs): for each of the 3 frames, the top tile, then the
	// bottom tile, 4bpp.
	RupeeChrsSize = 3 * 2 * 32
)

// rupeeSpin is how long each of the rupees' frames shows, in turn, as the game's frame counter ($7EC013) and its
// step ($7EC015) cycle them (kLinkDmaCtrs0 and kLinkDmaSources9):
var rupeeSpin = [6]struct{ frames, frame int }{{14, 0}, {4, 1}, {6, 2}, {16, 0}, {6, 1}, {8, 2}}

// RupeeTiles returns the rupees' top and bottom tiles (64 bytes) of chrs, RupeeChrsSize bytes, at game frame n.
func RupeeTiles(chrs []byte, n int) []byte {
	if len(chrs) < RupeeChrsSize {
		return nil
	}
	period := 0
	for _, s := range rupeeSpin {
		period += s.frames
	}
	n %= period
	if n < 0 {
		n += period
	}
	for _, s := range rupeeSpin {
		if n < s.frames {
			return chrs[s.frame*64 : s.frame*64+64]
		}
		n -= s.frames
	}
	return nil
}

// palettes returns the sprite palettes of a player: those they sent, the others from cgram.
func (p *PlayerSnapshot) palettes(cgram *[0x100]uint16) (pal [8][16]uint16) {
	for k := 0; k < 8; k++ {
		if p.PalMask&(1<<k) != 0 {
			pal[k] = p.Palettes[k]
		} else {
			copy(pal[k][:], cgram[0x80+k*16:0x90+k*16])
		}
	}
	return
}

// OAMFresh reports whether the player's whole OAM table is recent enough to draw at now (see oamStale).
func (p *PlayerSnapshot) OAMFresh(now time.Time) bool {
	return !p.OAMAt.IsZero() && now.Sub(p.OAMAt) < oamStale
}

// drawList draws OAM entries into sp, back to front, moved by (dx, dy) (the scroll offsets they were drawn with less
// the camera's), with the palettes pal and the chrs tile returns (nil: not drawn).
func (sp *spritePlane) drawList(list []Sprite, dx, dy int, pal *[8][16]uint16, tile func(c uint16) []byte) {
	for i := len(list) - 1; i >= 0; i-- {
		s := &list[i]
		if s.B[1] == 0xF0 {
			continue
		}
		x := int(s.B[0]) | int(s.B[4]&1)<<8
		if x >= 0x100 {
			x -= 0x200
		}
		y := int(s.B[1])
		if y >= 0xF0 {
			y -= 0x100
		}
		x += dx
		y += dy
		attr := s.B[3]
		size := 8
		if s.B[4]&2 != 0 {
			size = 16
		}
		hflip, vflip := attr&0x40 != 0, attr&0x80 != 0
		k := (attr >> 1) & 7
		prio := uint32(attr>>4) & 3
		flags := spriteOpaque | prio<<spritePrioShift
		if k >= 4 {
			flags |= spriteMath
		}
		chr := uint16(s.B[2]) | uint16(attr&1)<<8
		for ty := 0; ty < size/8; ty++ {
			for tx := 0; tx < size/8; tx++ {
				// the 8x8 tile at (tx, ty) of the sprite, which flips swap:
				rx, ry := tx, ty
				if hflip {
					rx = size/8 - 1 - tx
				}
				if vflip {
					ry = size/8 - 1 - ty
				}
				c := chr&0x100 | (chr+uint16(ry)*0x10)&0xF0 | (chr+uint16(rx))&0x0F
				t := tile(c)
				if t == nil {
					continue
				}
				sp.drawTile(x+tx*8, y+ty*8, t, &pal[k], hflip, vflip, flags)
			}
		}
	}
}

// chrTile returns the 32 bytes of 4bpp tile a player's chr shows, or nil: Link's and the follower's chrs from the
// player's facts, the others from the common table.
func (p *PlayerSnapshot) chrTile(c uint16, common []byte) []byte {
	if c < 0x40 {
		b := p.Chrs[c]
		if !b.OK {
			if IsStaticChr(c) && int(c)*32+32 <= len(common) {
				return common[int(c)*32 : int(c)*32+32]
			}
			return nil
		}
		if b.Data != nil {
			return b.Data
		}
		var fact []byte
		switch b.Fact {
		case factLink:
			fact = p.LinkFact
		case factFollower:
			fact = p.FollowerFact
		}
		o := int(b.Tile) << 5
		if o+32 > len(fact) {
			return nil
		}
		return fact[o : o+32]
	}
	if c >= 0x100 || int(c)*32+32 > len(common) {
		// name table 1 holds the room's own sprites, which players don't send:
		return nil
	}
	return common[int(c)*32 : int(c)*32+32]
}

func (sp *spritePlane) drawTile(x, y int, t []byte, pal *[16]uint16, hflip, vflip bool, flags uint32) {
	if x <= -8 || y <= -8 || x >= underworldmap.ViewWidth || y >= underworldmap.ViewHeight {
		return
	}
	for row := 0; row < 8; row++ {
		py := y + row
		if vflip {
			py = y + 7 - row
		}
		if py < 0 || py >= underworldmap.ViewHeight {
			continue
		}
		p0, p1, p2, p3 := t[row*2], t[row*2+1], t[16+row*2], t[16+row*2+1]
		for col := 0; col < 8; col++ {
			bit := 7 - col
			i := (p0>>bit)&1 | ((p1>>bit)&1)<<1 | ((p2>>bit)&1)<<2 | ((p3>>bit)&1)<<3
			if i == 0 {
				continue
			}
			px := x + col
			if hflip {
				px = x + 7 - col
			}
			if px < 0 || px >= underworldmap.ViewWidth {
				continue
			}
			sp[py*underworldmap.ViewWidth+px] = flags | uint32(pal[i]&0x7FFF)
		}
	}
}

// drawPlayers draws the sprites of the players in the room or area of the viewed player p, as p's camera at (cx, cy)
// shows them: the others first, then p in front. A player is drawn while their sprites are fresh, at a good time to
// draw, and in the same place, or in a screen transition (they send their sprites to both places then).
func (sp *spritePlane) drawPlayers(r *Roster, p *PlayerSnapshot, cx, cy int, cgram *[0x100]uint16, common []byte, now time.Time) {
	clear(sp[:])
	sp.drawPlayersOver(r, p, cx, cy, cgram, common, nil, nil, nil, now)
}

// drawObjects draws a room's objects (underworldmap.ObjectSprite: crystal switches, statues, NPCs) into sp, back to
// front, as a screen at camera (cx, cy) shows them, the crystal switches in the colour of the switches' state crystal.
func (sp *spritePlane) drawObjects(s *underworldmap.Scene, cx, cy int, cgram *[0x100]uint16, crystal uint8) {
	if len(s.Objects) == 0 || len(s.ObjChr) < 0x200*32 {
		return
	}
	for i := len(s.Objects) - 1; i >= 0; i-- {
		o := &s.Objects[i]
		attr := o.Attr
		if o.Type == underworldmap.SpriteTypeCrystalSwitch {
			attr = underworldmap.CrystalSwitchPalette(attr, crystal)
		}
		size := 8
		if o.Large {
			size = 16
		}
		x, y := o.X-cx, o.Y-cy
		if x <= -size || y <= -size || x >= underworldmap.ViewWidth || y >= underworldmap.ViewHeight {
			continue
		}
		hflip, vflip := attr&0x40 != 0, attr&0x80 != 0
		k := (attr >> 1) & 7
		flags := spriteOpaque | uint32(attr>>4)&3<<spritePrioShift
		if k >= 4 {
			flags |= spriteMath
		}
		var pal [16]uint16
		copy(pal[:], cgram[0x80+int(k)*16:0x90+int(k)*16])
		chr := uint16(o.Chr) | uint16(attr&1)<<8
		for ty := 0; ty < size/8; ty++ {
			for tx := 0; tx < size/8; tx++ {
				dx, dy := tx, ty
				if hflip {
					dx = size/8 - 1 - tx
				}
				if vflip {
					dy = size/8 - 1 - ty
				}
				c := chr&0x100 | (chr+uint16(dy)*0x10)&0xF0 | (chr+uint16(dx))&0x0F
				sp.drawTile(x+tx*8, y+ty*8, s.ObjChr[int(c)*32:int(c)*32+32], &pal, hflip, vflip, flags)
			}
		}
	}
}

// drawPlayersOver is drawPlayers over what sp has. While p's whole OAM table is fresh, it is drawn instead of p's
// sprites (objChr is the room's or area's OBJ chrs it shows, rupee the rupees' tiles it shows, RupeeTiles, drops
// draws its standing items' slots):
// everything p's screen shows, enemies and all. It reports whether it drew a rupee.
func (sp *spritePlane) drawPlayersOver(r *Roster, p *PlayerSnapshot, cx, cy int, cgram *[0x100]uint16, common, objChr, rupee []byte, drops *underworldmap.DropGfx, now time.Time) (rupees bool) {
	draw := func(o *PlayerSnapshot) {
		if o == p && o.InGame && o.OAMFresh(now) {
			rupees = sp.drawOAM(o, cx, cy, cgram, common, objChr, rupee, drops)
			return
		}
		if !o.InGame || isBadTimeToDraw(o.Module, o.SubModule) || now.Sub(o.SpritesAt) >= remoteSpritesStale {
			return
		}
		if o != p && !locationsEqual(o.Location, p.Location) && !isInScreenTransition(o.Module, o.SubModule) {
			return
		}
		sp.drawPlayer(o, cx, cy, cgram, common)
	}
	// later players are drawn over earlier ones, so p goes last:
	for _, o := range r.Players {
		if o != p {
			draw(o)
		}
	}
	draw(p)
	return
}
