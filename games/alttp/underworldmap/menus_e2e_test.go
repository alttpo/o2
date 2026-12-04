package underworldmap

import (
	"encoding/binary"
	"fmt"
	"o2/util/bsnesheadless"
	"os"
	"testing"
)

// The menus checked against the real game in bsnes-headless (see the bsnes-as repository's target-headless): the
// item menu's tilemap and the text box's tilemap and characters the game uploads to VRAM, compared with what Menus
// draws from the player's state as o2 reads it. Skipped unless the emulator, the US ROM and a save are next to the
// repository.

const menusHeadless = "../../../../bsnes-as/bsnes/out/bsnes-headless"

// menusROM and menusSRAM are the US ROM and its save, or O2_E2E_ROM and O2_E2E_SRAM:
var (
	menusROM  = envOr("O2_E2E_ROM", "../../../../alttp-us.sfc")
	menusSRAM = envOr("O2_E2E_SRAM", "../../../../alttp-us.srm")
)

func envOr(k, v string) string {
	if e := os.Getenv(k); e != "" {
		return e
	}
	return v
}

func startMenusHeadless(t *testing.T) (*bsnesheadless.Emu, *Menus) {
	return startMenusHeadlessROM(t, menusROM, menusSRAM)
}

// startMenusHeadlessROM starts the game in romPath with the save in sramPath.
func startMenusHeadlessROM(t *testing.T, romPath, sramPath string) (*bsnesheadless.Emu, *Menus) {
	if _, err := os.Stat(sramPath); err != nil {
		t.Skip(err)
	}
	h := bsnesheadless.Start(t, menusHeadless, romPath, "--sram="+sramPath)
	h.ScriptLoad()
	rom, err := os.ReadFile(romPath)
	if err != nil {
		t.Skip(err)
	}
	m, err := NewMenus(rom)
	if err != nil {
		t.Fatal(err)
	}
	return h, m
}

func diffWords(t *testing.T, name string, got, want []uint16, skip func(i int) bool) {
	t.Helper()
	n := 0
	for i := range want {
		if skip != nil && skip(i) {
			continue
		}
		if got[i] != want[i] {
			if n < 8 {
				t.Errorf("%s: word %d (row %d col %d): got $%04x, want $%04x", name, i, i/32, i%32, got[i], want[i])
			}
			n++
		}
	}
	if n > 0 {
		t.Errorf("%s: %d words differ", name, n)
	}
}

func TestMenusItemMenuMatchesGame(t *testing.T) {
	h, m := startMenusHeadless(t)
	h.ALTTPPlaying()
	for _, c := range []struct {
		name string
		item uint8
		sram map[uint32]uint8
	}{
		{name: "few items", item: 1, sram: map[uint32]uint8{0x7EF340: 2, 0x7EF343: 5}},
		{name: "many items", item: 5, sram: map[uint32]uint8{
			0x7EF340: 3, 0x7EF341: 2, 0x7EF342: 1, 0x7EF343: 10, 0x7EF344: 2, 0x7EF345: 1, 0x7EF346: 1, 0x7EF347: 1,
			0x7EF348: 1, 0x7EF349: 1, 0x7EF34A: 1, 0x7EF34B: 1, 0x7EF34C: 2, 0x7EF34D: 1, 0x7EF34E: 1, 0x7EF350: 1,
			0x7EF351: 1, 0x7EF352: 2, 0x7EF353: 2, 0x7EF354: 2, 0x7EF355: 1, 0x7EF356: 1, 0x7EF357: 1, 0x7EF359: 2,
			0x7EF35A: 2, 0x7EF35B: 1, 0x7EF374: 7, 0x7EF3C5: 3, 0x7EF37A: 0x15}},
		{name: "bottles", item: 16, sram: map[uint32]uint8{0x7EF34F: 2, 0x7EF35C: 2, 0x7EF35D: 4, 0x7EF35E: 3}},
	} {
		for a, v := range c.sram {
			h.Do("write $%06x %02x", a, v)
		}
		h.Do("write $7e0202 %02x", c.item)
		h.Do("input 1 start")
		h.Do("frame 4")
		h.Do("input 1")
		for k := 0; k < 60; k++ {
			h.Do("frame 2")
			b := h.Read(0x7E0010, 2)
			if s := h.Read(0x7E0200, 1)[0]; b[0] == 0x0E && b[1] == 0x01 && (s == 4 || s == 10) {
				break
			}
		}
		if s := h.Read(0x7E0200, 1)[0]; s != 4 && s != 10 {
			t.Fatalf("%s: the item menu didn't open: state %d", c.name, s)
		}
		for f := 0; f < 2; f++ {
			// two frames of the flashing circle, 16 frames apart:
			if f > 0 {
				h.Do("frame 16")
			}
			st := ItemMenuState{SRAM: h.Read(0x7EF000, 0x500), Item: h.Read(0x7E0202, 1)[0],
				State: h.Read(0x7E0200, 1)[0], Timer: h.Read(0x7E0207, 1)[0], BottleRow: h.Read(0x7E0205, 1)[0],
				Dungeon: h.U16(0x7E040C)}
			want := h.VRAM(0x6800, 0x400)
			got, err := m.ItemMenu(st)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: state %d timer $%02x", c.name, st.State, st.Timer)
			diffWords(t, fmt.Sprintf("%s %d", c.name, f), got[:], want, nil)
		}
		// close it:
		h.Do("input 1 start")
		h.Do("frame 4")
		h.Do("input 1")
		for k := 0; k < 60; k++ {
			h.Do("frame 4")
			if b := h.Read(0x7E0010, 2); (b[0] == 0x07 || b[0] == 0x09) && b[1] == 0 {
				break
			}
		}
	}
}

func readTextState(h *bsnesheadless.Emu) TextState {
	b := h.Read(0x7E1CD0, 0x25)
	return TextState{
		SRAM:            h.Read(0x7EF000, 0x500),
		Module:          h.Read(0x7E0010, 1)[0],
		TopLeft:         binary.LittleEndian.Uint16(b[0x02:]),
		Render:          b[0x04],
		MessagingModule: b[0x08],
		ReadPos:         binary.LittleEndian.Uint16(b[0x09:]),
		Scroll:          b[0x0F],
		Choice:          b[0x18],
		Wait2:           b[0x19],
		Message:         binary.LittleEndian.Uint16(b[0x20:]),
		Number:          binary.LittleEndian.Uint16(b[0x22:]),
	}
}

func TestMenusTextMatchesGame(t *testing.T) {
	h, m := startMenusHeadless(t)
	h.ALTTPPlaying()
	for _, c := range []struct {
		msg  uint16
		keys []string
	}{
		{0x0020, []string{"a"}},
		// choices: the game draws the message of the choice made over the box:
		{0x0088, []string{"a", "down", "up", "down"}},
		{0x013A, []string{"a", "down", "up", "down"}},
		{0x0095, []string{"a", "down", "up", "down"}},
	} {
		msg := c.msg
		// a dialog as an NPC starts one:
		h.Do("write $7e1cf0 %02x%02x", uint8(msg), uint8(msg>>8))
		h.Do("write $7e010c %02x", h.Read(0x7E0010, 1)[0])
		h.Do("write $7e1cd8 00")
		h.Do("write $7e0011 02")
		h.Do("write $7e0010 0e")
		s := m.NewTextSession()
		checked, midFrame, chosen := 0, 0, 0
		for k := 0; k < 40; k++ {
			h.Do("frame %d", 3+k%5)
			b := h.Read(0x7E0010, 2)
			if b[0] != 0x0E || b[1] != 0x02 {
				break
			}
			st := readTextState(h)
			// at a key to press, go on, or change the choice:
			if k%6 == 5 {
				h.Do("input 1 %s", c.keys[k/6%len(c.keys)])
				h.Do("frame 2")
				h.Do("input 1")
				st = readTextState(h)
			}
			// the screen shows the state's VRAM uploads once the next NMI made them:
			h.Do("frame 1")
			want := h.VRAM(0x6000, 0x400)
			wantChr := h.VRAM(0x7C00, TextChrSize/2)
			ts, err := s.Step(st, 0)
			if err != nil {
				t.Fatal(err)
			}
			if !TextShown(&st) {
				if ts != nil {
					t.Errorf("message $%03x at %d: a box while none is shown", msg, k)
				}
				continue
			}
			checked++
			if st.Message != msg {
				chosen++
			}
			name := fmt.Sprintf("message $%03x at %d (render %d, pos %d, scroll %d)", msg, k, st.Render, st.ReadPos, st.Scroll)
			if st.Scroll&0x0F != 0 {
				// scrolling: the game's scroll frames lag, so the state and VRAM are read in the middle of one:
				t.Logf("%s: scrolling", name)
				continue
			}
			if r2, p2, s2 := textProgress(m.e.sys.WRAM[:]); r2 != st.Render || p2 != st.ReadPos || s2 != st.Scroll {
				// read in the middle of the game's frame (a scroll moves the text 5 lines a frame), which the
				// session can only be at the end of:
				t.Logf("%s: read mid-frame; the session is at %d %d %d", name, r2, p2, s2)
				midFrame++
				continue
			}
			diffWords(t, name+" tilemap", ts.Tilemap[:], want, func(i int) bool {
				x, y := i%32, i/32
				// tile $7F is blank, whatever its palette and priority:
				blank := ts.Tilemap[i]&0x3FF == 0x7F && want[i]&0x3FF == 0x7F
				return blank || x < ts.X || x >= ts.X+ts.W || y < ts.Y || y >= ts.Y+ts.H
			})
			gotChr := make([]uint16, TextChrSize/2)
			for i := range gotChr {
				gotChr[i] = binary.LittleEndian.Uint16(ts.Chr[i*2:])
			}
			diffWords(t, name+" chr", gotChr, wantChr, nil)
			if t.Failed() {
				return
			}
		}
		s.Close()
		if len(c.keys) > 1 && chosen == 0 {
			t.Errorf("message $%03x: no choice made", msg)
		}
		t.Logf("message $%03x: %d states checked, %d with a choice made", msg, checked, chosen)
		if midFrame > 3 {
			t.Errorf("message $%03x: %d states read mid-frame", msg, midFrame)
		}
		if checked < 5 {
			t.Errorf("message $%03x: only %d states with a box", msg, checked)
		}
		h.ALTTPWaitPlaying()
	}
}
