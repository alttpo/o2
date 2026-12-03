package underworldmap

import (
	"fmt"
	"o2/util/bsnesheadless"
	"strconv"
	"strings"
	"testing"
)

// toFileSelect runs the game from its start to the file select's menu.
func toFileSelect(t *testing.T, h *bsnesheadless.Emu) {
	h.Do("frame 200")
	for i := 0; i < 60; i++ {
		if b := h.Read(0x7E0010, 2); b[0] == 0x01 && b[1] == 0x05 {
			h.Do("frame 10")
			return
		}
		h.Do("input 1 start")
		h.Do("frame 4")
		h.Do("input 1")
		h.Do("frame 20")
	}
	t.Fatal("never got to the file select")
}

// fileSelectState reads the player's file select state as o2 sends it.
func fileSelectState(h *bsnesheadless.Emu) FileSelectState {
	b := h.Read(0x7E0010, 0x0B)
	st := FileSelectState{Module: b[0], SubModule: b[1], SubSubModule: h.Read(0x7E00B0, 1)[0], Frame: b[0x0A],
		NameScroll: h.U16(0x7E0630), NameSlot: h.U16(0x7E0200)}
	copy(st.Cursors[:], h.Read(0x7E00C8, 6))
	copy(st.NameEntry[:], h.Read(0x7E0B10, 7))
	st.SaveFiles = make([]byte, saveSlots*saveSlotSize)
	for k := 0; k < saveSlots; k++ {
		for _, s := range [][2]int{{0x359, 3}, {0x36C, 1}, {0x3D9, 14}, {0x405, 2}} {
			o := k*saveSlotSize + s[0]
			copy(st.SaveFiles[o:], h.Read(0x700000+uint32(o), s[1]))
		}
	}
	return st
}

func compareScreen(t *testing.T, h *bsnesheadless.Emu, name string, s *PPUScreen) {
	t.Helper()
	t.Logf("%s: BGMODE $%02x SC %x TM $%02x TS $%02x OBSEL $%02x INIDISP $%02x CGWSEL $%02x CGADSUB $%02x scroll %v", name, s.BGMode, s.BGSC, s.TM, s.TS, s.OBSel, s.IniDisp, s.CGWSel, s.CGADSub, s.Scroll)
	g := h.Read(0x7E0000, 0x200)
	t.Logf("%s: the game's $94 %02x $1C %02x $1D %02x $13 %02x $99 %02x $9A %02x scroll %04x %04x %04x %04x %04x %04x", name, g[0x94], g[0x1C], g[0x1D], g[0x13], g[0x99], g[0x9A],
		h.U16(0x7E0120), h.U16(0x7E0124), h.U16(0x7E011E), h.U16(0x7E0122), h.U16(0x7E00E4), h.U16(0x7E00EA))
	for bg := 0; bg < 3; bg++ {
		base := int(s.BGSC[bg]>>2) << 10
		n := 0x400 << (s.BGSC[bg] & 1) << (s.BGSC[bg] >> 1 & 1)
		want := h.VRAM(base, n)
		diff := 0
		for i, w := range want {
			o := (base + i) * 2 & 0xFFFF
			got := uint16(s.VRAM[o]) | uint16(s.VRAM[o+1])<<8
			if got != w {
				if diff < 20 {
					t.Errorf("%s: BG%d word $%04x: got $%04x, want $%04x", name, bg+1, base+i, got, w)
				}
				diff++
			}
		}
		if diff > 0 {
			t.Errorf("%s: BG%d: %d words differ", name, bg+1, diff)
		}
	}
	oam := h.Exec(`for (uint i = 0; i < 128; i++) { auto @o = ppu::oam[i]; message(fmtInt(o.x) + " " + fmtInt(o.y) + " " + fmtInt(o.character)); }`)
	n := 0
	for i, l := range oam {
		e := s.OAM[i*4:]
		x := int(e[0]) | int(s.OAM[0x200+i/4]>>(i%4*2)&1)<<8
		got := fmt.Sprintf("%d %d %d", x, e[1], int(e[2])|int(e[3]&1)<<8)
		if got != l && !(e[1] == 0xF0 && strings.Fields(l)[1] == "240") {
			if n < 4 {
				t.Errorf("%s: OAM %d: got %s, want %s", name, i, got, l)
			}
			n++
		}
	}
	cg := h.Exec(`for (uint k = 0; k < 256; k++) message(fmtHex(ppu::cgram[k], 4));`)
	var bad []int
	for i, l := range cg {
		if i >= 209 && i <= 215 || i == 239 {
			// the title screen's leftovers (sprite palette 5's left half), which the file select keeps but the
			// emulator, which doesn't run the intro, doesn't have:
			continue
		}
		w, _ := strconv.ParseUint(l, 16, 16)
		if uint16(w) != s.CGRAM[i] {
			bad = append(bad, i)
		}
	}
	if len(bad) > 0 {
		t.Errorf("%s: CGRAM differs at %v", name, bad)
		for _, i := range bad[:min(len(bad), 8)] {
			t.Logf("CGRAM %d: got $%04x, want %s", i, s.CGRAM[i], cg[i])
		}
	}
}

func TestFileSelectMatchesGame(t *testing.T) {
	h, m := startMenusHeadless(t)
	toFileSelect(t, h)
	for _, step := range []struct {
		name string
		keys []string
	}{
		{"menu", nil},
		{"menu cursor", []string{"down"}},
		{"copy", []string{"down", "down", "a"}},
		{"copy target", []string{"a"}},
		{"copy confirm", []string{"a"}},
		{"back", []string{"down", "a"}},
		{"erase", []string{"down", "down", "down", "down", "a"}},
		{"erase confirm", []string{"a"}},
		{"back again", []string{"down", "a"}},
		{"name", []string{"up", "up", "up", "a"}},
		{"name typed", []string{"a", "right", "a"}},
	} {
		for _, k := range step.keys {
			h.Do("input 1 %s", k)
			h.Do("frame 3")
			h.Do("input 1")
			h.Do("frame 12")
		}
		h.Do("frame 20")
		st := fileSelectState(h)
		t.Logf("%s: module $%02x $%02x $%02x cursors % x", step.name, st.Module, st.SubModule, st.SubSubModule, st.Cursors)
		s, err := m.FileSelect(st)
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		h.Do("frame 1")
		compareScreen(t, h, step.name, s)
		if t.Failed() {
			return
		}
	}
}
