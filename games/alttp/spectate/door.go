package spectate

import (
	"bytes"
	"encoding/binary"
	"o2/games/alttp/underworldmap"
)

// Entering a house's wooden door: Overworld_UseEntrance draws the door open (two map16 tiles, $0DA4 and $0DA6 in US
// ROMs, $0D9E and $0DA0 in JP ROMs) with DrawPersistentMap16 when Link walks into it facing up, without adding it to
// the map16 change log that players send, then closes the iris (module $0F). Views draw the door open while the
// player's iris closes in the overworld.

// doorOpenCode is Overworld_UseEntrance's `CMP.w #$40E9 : BNE : DEY : DEY : TYX : LDA.w #open_left : JSL
// DrawPersistentMap16 : LDA.w #open_right`; the tiles are the LDAs' operands:
var doorOpenCode = []byte{0xC9, 0xE9, 0x40, 0xD0}

const (
	doorOpenLeftUS  = 0x0DA4
	doorOpenRightUS = 0x0DA6
)

// findDoorOpenTiles reads the open door's map16 tiles from rom's code, or returns the US ROM's.
func findDoorOpenTiles(rom []byte) (left, right uint16) {
	for i := 0; ; {
		k := bytes.Index(rom[i:], doorOpenCode)
		if k < 0 {
			return doorOpenLeftUS, doorOpenRightUS
		}
		i += k
		c := rom[i:]
		// BNE rel, DEY, DEY, TYX, LDA.w #left, JSL long, LDA.w #right:
		if len(c) >= 18 && c[5] == 0x88 && c[6] == 0x88 && c[7] == 0xBB && c[8] == 0xA9 && c[11] == 0x22 && c[15] == 0xA9 {
			return binary.LittleEndian.Uint16(c[9:]), binary.LittleEndian.Uint16(c[16:])
		}
		i++
	}
}

// doorUnderLink returns the offset into the area's map16 array of the left half of the wooden door Link at (x, y)
// walked into, as Overworld_UseEntrance finds it: the map16 tile under Link's feet if its top right map8 tile is the
// door's ($0E9), or the one left of it if the tile right of it starts with the mirrored one. Link goes on walking up
// while the iris closes (Module0F_SpotlightClose), so the door may be a few rows below his feet by then.
func doorUnderLink(s *underworldmap.Scene, x, y uint16) (pos int, ok bool) {
	if s.Wrap || s.Map16 == nil {
		return 0, false
	}
	map8 := func(i, k int) uint16 {
		if i < 0 || i >= len(s.Map16) {
			return 0
		}
		d := int(s.Map16[i])*4 + k
		if d >= len(s.Defs) {
			return 0
		}
		return s.Defs[d] & 0x41FF
	}
	cx := int(x) - s.Origin.X
	for dy := 0; dy <= doorWalkedPast; dy += 16 {
		cy := int(y) + 7 + dy - s.Origin.Y
		if cx < 0 || cy < 0 || cx >= s.W*8 || cy >= s.H*8 {
			return 0, false
		}
		i := cy>>4*64 + cx>>4
		switch {
		case map8(i, 1) == 0x00E9:
			return i * 2, true
		case map8(i+1, 0) == 0x40E9:
			return (i - 1) * 2, true
		}
	}
	return 0, false
}

// doorWalkedPast is how far Link's feet can get above the door's row while the iris closes, in pixels:
const doorWalkedPast = 32
