package underworldmap

import "encoding/binary"

// A room's lightable torches (RoomDraw_LightableTorch) are registered in the manipulable object slots right after the
// manipulables: torch t is slot $0478/2 + t, with its tilemap position in $0540 (bit 15 set while it is lit). The room
// loader draws them lit or not as the dungeon's torch data says; a player lights one with the lamp or the fire rod
// (LightTorch, $0333 = $C0 + t), which draws it lit. The Loader lights each torch the room loads unlit with the
// game's own routine and keeps its lit tiles, so the views can show the torches the players lit.

// TorchTiles are the 4 tilemap words of a torch lit, at its position Pos (as a manipulable object's; see set16x16).
type TorchTiles struct {
	Pos   uint16
	Tiles [4]uint16
}

const (
	manipCount   = 0x0478
	manipPos     = 0x0540
	manipSlots   = 16
	torchControl = 0x0333
	// torchMax is the number of torches a room can have (the game's 16 torch timers at $04F0):
	torchMax = 16
)

// readTorches fills s.Torches for the room the emulator loaded: index t the lit tiles of torch t, or nil for a torch
// the room loads lit. It changes the tilemaps in WRAM, so it runs after the rest of the scene is read.
func (e *emu) readTorches(s *Scene) error {
	if e.a.lightTorch == 0 {
		return nil
	}
	w := e.sys.WRAM[:]
	base := int(binary.LittleEndian.Uint16(w[manipCount:]))
	if base&1 != 0 || base > manipSlots*2 {
		return nil
	}
	base >>= 1
	for t := 0; base+t < manipSlots && t < torchMax; t++ {
		pos := binary.LittleEndian.Uint16(w[manipPos+(base+t)*2:])
		if pos&0x7FFF == 0 {
			break
		}
		if pos&0x8000 != 0 {
			s.Torches = append(s.Torches, nil)
			continue
		}
		w[torchControl] = 0xC0 | byte(t)
		if err := e.callLong(e.a.lightTorch); err != nil {
			return err
		}
		pos &= 0x3FFF
		tt := &TorchTiles{Pos: pos}
		bg := 0x2000 + int(pos&0x2000)
		for k, o := range manipTileOffsets {
			tt.Tiles[k] = binary.LittleEndian.Uint16(w[bg+int((pos+o)&0x1FFF):])
		}
		s.Torches = append(s.Torches, tt)
	}
	return nil
}

// SetTorches draws the room's torches lit (bit t of lit for torch t) into ov.
func (s *Scene) SetTorches(ov *Overlay, lit uint16) {
	for t, tt := range s.Torches {
		if lit&(1<<t) != 0 && tt != nil {
			s.set16x16(ov, tt.Pos, tt.Tiles)
		}
	}
}
