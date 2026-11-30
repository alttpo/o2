package underworldmap

import (
	"encoding/binary"
	"testing"

	"github.com/alttpo/snes/asm"
)

// the game routines the overlays are checked against, by ROM: Overworld_DrawMap16 (A = map16 tile, X = offset in
// $7E2000; queues a stripe of the tile's 4 map8 words), RoomDraw_16x16Single (Y = slot*2; draws the slot's
// replacement tiles into $7E2000/$7E4000; ends with RTS) and an RTL in its bank:
type overlayRoutines struct {
	drawMap16, roomDraw16x16, bank01RTL uint32
}

func routinesFor(rom []byte) overlayRoutines {
	if rom[headerDestination] == 0x01 {
		return overlayRoutines{0x1BC980, 0x01D828, 0x01D827}
	}
	return overlayRoutines{0x1BC980, 0x01D826, 0x01D825}
}

// callScratch runs code emitted at the end of the scratch RAM.
func (e *emu) callScratch(t *testing.T, emit func(a *asm.Emitter)) {
	t.Helper()
	const at = scratchSize - 0x100
	a := asm.NewEmitter(e.scratch00[at:], false)
	a.SetBase(0x00_0000 | scratchBase + at)
	emit(a)
	a.STP()
	if err := a.Finalize(); err != nil {
		t.Fatal(err)
	}
	if err := e.call(0x00_0000 | scratchBase + at); err != nil {
		t.Fatal(err)
	}
}

// The game's Overworld_DrawMap16 draws a map16 tile as the same 4 map8 words SetMap16 puts in the overlay.
func TestMap16OverlayMatchesGame(t *testing.T) {
	rom := loaderTestROM(t)
	l := NewLoader(rom)
	sram := make([]byte, 0x500)
	s, err := l.LoadArea(0x18, sram)
	if err != nil {
		t.Fatal(err)
	}
	r := routinesFor(l.rom)
	e := l.e
	w := e.sys.WRAM[:]
	checked := 0
	for i, c := range []struct{ pos, tile uint16 }{
		{0x0000, 0x0036}, {0x0102, 0x0DC5}, {0x0F3E, 0x0101}, {0x1F7E, 0x0034}, {0x0880, 0x0DB4}, {0x0882, 0x0DB5},
	} {
		binary.LittleEndian.PutUint16(w[0x1000:], 0)
		e.callScratch(t, func(a *asm.Emitter) {
			a.REP(0x30)
			a.LDA_imm16_w(c.tile)
			a.LDX_imm16_w(c.pos)
			a.JSL(r.drawMap16)
		})
		// the stripe: vram address, length, 2 words, vram address + $20, length, 2 words:
		stripe := w[0x1002:]
		game := [4]uint16{
			binary.LittleEndian.Uint16(stripe[4:]), binary.LittleEndian.Uint16(stripe[6:]),
			binary.LittleEndian.Uint16(stripe[12:]), binary.LittleEndian.Uint16(stripe[14:]),
		}
		var ov Overlay
		s.SetMap16(&ov, c.pos, c.tile)
		m := int(c.pos) / 2
		row, col := m/64, m%64
		ours := [4]uint16{
			ov[1][(row*2)*s.W+col*2], ov[1][(row*2)*s.W+col*2+1],
			ov[1][(row*2+1)*s.W+col*2], ov[1][(row*2+1)*s.W+col*2+1],
		}
		if game != ours {
			t.Errorf("entry %d ($%04x = $%04x): the game draws % 04x; the overlay has % 04x", i, c.pos, c.tile, game, ours)
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("nothing checked")
	}
}

// The game's RoomDraw_16x16Single draws a revealed object's replacement tiles where SetManip puts them.
func TestManipOverlayMatchesGame(t *testing.T) {
	rom := loaderTestROM(t)
	l := NewLoader(rom)
	sram := make([]byte, 0x500)
	r := routinesFor(l.rom)
	checked, changed := 0, 0
	// rooms with pots, rocks, pegs and push blocks: Hyrule Castle, the Eastern Palace, the Desert Palace, the
	// Tower of Hera's basement, Link's house:
	for _, room := range []struct {
		n        uint16
		entrance uint8
	}{{0x0061, 0x04}, {0x00C9, 0x08}, {0x00B9, 0x08}, {0x0084, 0x09}, {0x0087, 0x33}, {0x0104, 0x00}} {
		s, err := l.LoadRoom(room.n, room.entrance, sram)
		if err != nil {
			t.Fatal(err)
		}
		e := l.e
		w := e.sys.WRAM[:]
		for i, b := range s.Manip {
			if manipIsPushBlock(b.Type) {
				continue
			}
			// the game's own drawing, from the loaded room:
			if _, err = l.LoadRoom(room.n, room.entrance, sram); err != nil {
				t.Fatal(err)
			}
			e.callScratch(t, func(a *asm.Emitter) {
				a.REP(0x30)
				a.LDY_imm16_w(uint16(i * 2))
				a.JSRBanked(r.roomDraw16x16, r.bank01RTL)
			})
			var ov Overlay
			s.SetManip(&ov, []ManipState{{Type: b.Type, ObjX: b.ObjX, Pos: b.Pos, Revealed: true}})
			bg := 0
			if b.Pos&0x2000 != 0 {
				bg = 1
			}
			for _, o := range manipTileOffsets {
				ti := int((b.Pos+o)&0x1FFF) / 2
				game := binary.LittleEndian.Uint16(w[0x2000+bg*0x2000+ti*2:])
				if game != s.BG[bg][ti] {
					changed++
				}
				if ours, ok := ov[bg][ti]; !ok || ours != game {
					t.Errorf("room $%03x slot %d ($%04x at $%04x): tile %d: the game draws $%04x; the overlay has $%04x",
						room.n, i, b.Type, b.Pos, ti, game, ours)
				}
			}
			checked++
		}
	}
	if checked == 0 || changed == 0 {
		t.Fatalf("%d manipulable objects checked, %d tiles changed by the game", checked, changed)
	}
	t.Logf("%d objects checked, %d tiles changed", checked, changed)
}

// A push block moved from where the room loads it leaves its replacement tiles and is drawn where it is.
func TestManipPushBlock(t *testing.T) {
	s := &Scene{W: 64, H: 64, BG: [2][]uint16{make([]uint16, 0x1000), make([]uint16, 0x1000)}, Wrap: true}
	base := ManipBase{Type: 0x0000, ObjX: 0x0010, Pos: 0x0204, Tiles: [4]uint16{1, 2, 3, 4}}
	s.Manip = []ManipBase{base}
	for k, o := range manipTileOffsets {
		s.BG[0][int(base.Pos+o)/2] = uint16(0x100 + k)
	}
	var ov Overlay
	s.SetManip(&ov, []ManipState{{Type: 0xFFFF, ObjX: 0x0010, Pos: 0x0304}})
	for k, o := range manipTileOffsets {
		if got := ov[0][int(base.Pos+o)/2]; got != base.Tiles[k] {
			t.Errorf("old place tile %d: $%04x", k, got)
		}
		if got := ov[0][int(0x0304+o)/2]; got != uint16(0x100+k) {
			t.Errorf("new place tile %d: $%04x", k, got)
		}
	}
	// a block that fell into a pit leaves only its replacement tiles:
	ov = Overlay{}
	s.SetManip(&ov, []ManipState{{Type: 0x0004, ObjX: 0x0010, Pos: 0x0304}})
	if len(ov[0]) != 4 {
		t.Errorf("fallen block drew %d tiles", len(ov[0]))
	}
	// unmoved, nothing:
	ov = Overlay{}
	s.SetManip(&ov, []ManipState{{Type: 0x0000, ObjX: 0x0010, Pos: 0x0204}})
	if len(ov[0]) != 0 {
		t.Errorf("an unmoved block drew %d tiles", len(ov[0]))
	}
}
