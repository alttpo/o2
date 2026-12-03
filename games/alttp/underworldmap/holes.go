package underworldmap

import "encoding/binary"

// Star tiles and floor switches open and close holes in some rooms (Misery Mire, Turtle Rock, Ice Palace, ...): a room
// tag (Dung_TagRoutine_Func2) picks room overlay av when the room starts, and Link stepping on a switch tile picks
// av or av+1 by the tile ($04BA), toggles $04BC, swaps the star tiles' two chrs (Dungeon_RestoreStarTileChr: VRAM
// word $3ED0 from $7EBDC0 in the order $04BC says) and switches to Module07_03_OverlayChange, which draws the overlay
// into BG2's tilemap. A couple of other tags draw one overlay once (RoomTag_Holes2, a chest's holes). The overlays
// live only while the room is loaded, so the Loader draws each of a room's with the game's own routine and keeps the
// tilemap words that change, and the views draw the one the player's star switch message names.

// HoleTile is a word of a room's BG2 tilemap (Scene.BG[0]) as a room overlay draws it.
type HoleTile struct {
	I uint16
	Z uint16
}

// StarChr is the first of the star tiles' two BG chrs (VRAM word $3ED0); $04BC = 1 swaps it with the next.
const StarChr = 0x1ED

// roomTagOverlays are the overlays room tags draw: a switch tag's two (a toggle starts at the first, so the second
// is drawn first), or the one a tag draws once.
var roomTagOverlays = map[uint8][]uint8{
	0x21: {2, 1}, 0x23: {4, 3}, 0x34: {7, 6}, 0x35: {9, 8}, 0x36: {11, 10}, 0x37: {13, 12}, 0x39: {15, 14},
	0x3A: {17, 16},
	0x24: {5}, 0x3B: {0x12},
}

// switchTags are the room tags whose switches toggle $04BC (the star tiles' chrs):
var switchTags = map[uint8]bool{0x21: true, 0x23: true, 0x34: true, 0x35: true, 0x36: true, 0x37: true, 0x39: true,
	0x3A: true}

// readHoles fills s.Holes and s.StarTiles for the room the emulator loaded. It draws into the tilemaps and puts
// them back after.
func (e *emu) readHoles(s *Scene) error {
	pc := e.a.applyRoomHolesOverlay
	if pc == 0 {
		return nil
	}
	// REP #$30 : LDA $BA, in case a ROM moved it:
	if o := int(romOffset(pc)); o+4 > len(e.sys.ROM) || e.sys.ROM[o] != 0xC2 || e.sys.ROM[o+1] != 0x30 ||
		e.sys.ROM[o+2] != 0xA5 || e.sys.ROM[o+3] != 0xBA {
		return nil
	}
	w := e.sys.WRAM[:]
	tags := [2]uint8{w[0xAE], w[0xAF]}
	if roomTagOverlays[tags[0]] == nil && roomTagOverlays[tags[1]] == nil {
		return nil
	}
	const bg2, size = 0x2000, 0x2000
	base := append([]byte(nil), w[bg2:bg2+size]...)
	saved04BA := w[0x04BA]
	defer func() {
		copy(w[bg2:], base)
		w[0x04BA] = saved04BA
		e.setWRAM16(0xBA, 0)
	}()
	diff := func() (d []HoleTile) {
		for i := 0; i < size/2; i++ {
			if z := binary.LittleEndian.Uint16(w[bg2+i*2:]); z != binary.LittleEndian.Uint16(base[i*2:]) {
				d = append(d, HoleTile{I: uint16(i), Z: z})
			}
		}
		return d
	}
	for _, tag := range tags {
		ovs := roomTagOverlays[tag]
		if ovs == nil {
			continue
		}
		if switchTags[tag] {
			s.StarTiles = true
		}
		copy(w[bg2:], base)
		for _, ov := range ovs {
			w[0x04BA] = ov
			e.setWRAM16(0xBA, 0)
			if err := e.callLong(pc); err != nil {
				return err
			}
			if s.Holes == nil {
				s.Holes = make(map[uint8][]HoleTile)
			}
			s.Holes[ov] = diff()
		}
	}
	return nil
}

// SetHoles draws room overlay ov (the player's $04BA) into o, if the room has it.
func (s *Scene) SetHoles(o *Overlay, ov uint8) {
	tiles, ok := s.Holes[ov]
	if !ok {
		return
	}
	if o[0] == nil {
		o[0] = make(map[int]uint16)
	}
	for _, t := range tiles {
		o[0][int(t.I)] = t.Z
	}
}
