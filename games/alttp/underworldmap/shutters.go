package underworldmap

import "encoding/binary"

// A room's shutters (trap doors, door types $18 and $44) are open or closed by $0468, which lives only while the room
// is loaded: a room loads with them closed (but for the one Link came in through from the room next to it, which the
// game closes behind him), and room tags open and close them all at once (OperateShutterDoors). The Loader draws a
// room's shutters both ways with the game's own routine and keeps the tiles that differ, so the views can show them
// as the player's game has them.

// ShutterTile is a tilemap word that differs between a room's shutters closed and open: BG and I index Scene.BG.
type ShutterTile struct {
	BG             uint8
	I              uint16
	Closed, Opened uint16
}

const (
	// $1980: door types of the room's 12 door slots; $0468: the shutters' state; $0690: OperateShutterDoors's step:
	shutterDoorTypes = 0x1980
	shutterDoorSlots = 12
	shutterState     = 0x0468
	shutterStep      = 0x0690
)

// readShutters fills s.Shutters for the room the emulator loaded, if it has shutters. It changes the tilemaps in
// WRAM, so it runs after the rest of the scene is read.
func (e *emu) readShutters(s *Scene) error {
	w := e.sys.WRAM[:]
	has := false
	for k := 0; k < shutterDoorSlots; k++ {
		if t := w[shutterDoorTypes+k*2] & 0xFE; t == 0x18 || t == 0x44 {
			has = true
			break
		}
	}
	if !has {
		return nil
	}
	// the last of OperateShutterDoors's steps, which draws the shutters done moving:
	run := func(state uint16) error {
		e.setWRAM16(shutterState, state)
		e.setWRAM16(shutterStep, 7)
		return e.call(e.pcOperateShutters)
	}
	const tiles = 0x1000
	var closed [2][tiles]uint16
	if err := run(1); err != nil {
		return err
	}
	for bg := range closed {
		for i := range closed[bg] {
			closed[bg][i] = binary.LittleEndian.Uint16(w[0x2000+bg*0x2000+i*2:])
		}
	}
	if err := run(0); err != nil {
		return err
	}
	for bg := range closed {
		for i := range closed[bg] {
			if o := binary.LittleEndian.Uint16(w[0x2000+bg*0x2000+i*2:]); o != closed[bg][i] {
				s.Shutters = append(s.Shutters, ShutterTile{BG: uint8(bg), I: uint16(i), Closed: closed[bg][i], Opened: o})
			}
		}
	}
	return nil
}

// SetShutters draws the room's shutters open or closed into ov.
func (s *Scene) SetShutters(ov *Overlay, open bool) {
	for _, t := range s.Shutters {
		if ov[t.BG] == nil {
			ov[t.BG] = make(map[int]uint16)
		}
		if open {
			ov[t.BG][int(t.I)] = t.Opened
		} else {
			ov[t.BG][int(t.I)] = t.Closed
		}
	}
}
