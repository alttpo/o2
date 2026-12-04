package underworldmap

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"o2/util/bsnesheadless"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// toFileSelect runs the game from its start to the file select's menu (submodule $05, $04 in JP 1.0).
func toFileSelect(t *testing.T, h *bsnesheadless.Emu, m *Menus) {
	menu := 0x04 + m.e.a.fileSelectSteps
	h.Do("frame 200")
	for i := 0; i < 60; i++ {
		if b := h.Read(0x7E0010, 2); b[0] == 0x01 && b[1] == menu {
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
	// the spans of the game's menustate.go (menuSaveFileSpans, menuSaveFileName):
	for k := 0; k < saveSlots; k++ {
		for _, s := range [][2]int{{0x340, 0x50}, {0x3D9, 14}, {0x401, 6}, {0x470, 1}} {
			o := k*saveSlotSize + s[0]
			copy(st.SaveFiles[o:], h.Read(0x700000+uint32(o), s[1]))
		}
	}
	copy(st.SaveFiles[0x500:], h.Read(0x700500, 24))
	return st
}

func compareScreen(t *testing.T, h *bsnesheadless.Emu, name string, s *PPUScreen, jp bool) {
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
	// the chrs the screen draws with, which the game uploads to VRAM: those of the BGs' tiles and of the sprites
	// on screen (8x8 and 16x16, OBSEL $02):
	all := h.VRAM(0, 0x8000)
	word := func(i int) uint16 { return uint16(s.VRAM[i*2&0xFFFF]) | uint16(s.VRAM[i*2+1&0xFFFF])<<8 }
	chrDiffers := func(a, words int) bool {
		for j := a; j < a+words; j++ {
			if word(j&0x7FFF) != all[j&0x7FFF] {
				return true
			}
		}
		return false
	}
	for bg := 0; bg < 3; bg++ {
		base := int(s.BGSC[bg]>>2) << 10
		nba, words := int(s.BG12NBA>>(bg*4)&0xF)<<12, 16
		if bg == 2 {
			nba, words = int(s.BG34NBA&0xF)<<12, 8
		}
		var bad []string
		for i := 0; i < 0x800; i++ {
			c := int(word(base+i)) & 0x3FF
			if chrDiffers(nba+c*words, words) && len(bad) < 16 {
				bad = append(bad, fmt.Sprintf("$%03x", c))
			}
		}
		if len(bad) > 0 {
			t.Errorf("%s: BG%d chrs differ: %v", name, bg+1, bad)
		}
	}
	var badOBJ []string
	for i := 0; i < 128; i++ {
		e := s.OAM[i*4:]
		if e[1] >= 0xE0 {
			continue
		}
		c := int(e[2]) | int(e[3]&1)<<8
		cs := []int{c}
		if s.OAM[0x200+i/4]>>(i%4*2+1)&1 != 0 {
			cs = append(cs, c+1, c+16, c+17)
		}
		for _, c := range cs {
			a := int(s.OBSel&7) << 13
			if c&0x100 != 0 {
				a += (int(s.OBSel>>3&3) + 1) << 12
			}
			if chrDiffers(a+(c&0xFF)*16, 16) {
				badOBJ = append(badOBJ, fmt.Sprintf("OAM %d chr $%03x", i, c))
			}
		}
	}
	if len(badOBJ) > 0 {
		t.Errorf("%s: sprite chrs differ: %v", name, badOBJ)
	}
	cg := h.Exec(`for (uint k = 0; k < 256; k++) message(fmtHex(ppu::cgram[k], 4));`)
	var bad []int
	for i, l := range cg {
		if i >= 209 && i <= 215 || i == 239 {
			// the title screen's leftovers (sprite palette 5's left half), which the file select keeps but the
			// emulator, which doesn't run the intro, doesn't have:
			continue
		}
		if jp && (i == 113 || i >= 145 && i <= 151 || i >= 177 && i <= 183) {
			// the JP title screen leaves these black (sprite palettes 1 and 3's left halves, BG palette 7's
			// first color), where the emulator has the intro's colors; nothing on the file select draws with
			// them (Link's sword and shield use their palettes' right halves):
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
	t.Run("US", func(t *testing.T) { testFileSelectMatchesGame(t, menusROM, menusSRAM) })
	// JP 1.0 has a submodule less in each of the file select's modules (see romAddresses.fileSelectSteps), as do
	// the randomizers built on it:
	t.Run("JP", func(t *testing.T) {
		testFileSelectMatchesGame(t, "../../../../alttp-jp.sfc", "../../../../alttp-jp.srm")
	})
	// another ROM and save (O2_E2E_ROM, O2_E2E_SRAM), a randomizer's:
	if os.Getenv("O2_E2E_ROM") != "" {
		t.Run("O2_E2E_ROM", func(t *testing.T) { testFileSelectMatchesGame(t, menusROM, menusSRAM) })
	}
}

func testFileSelectMatchesGame(t *testing.T, romPath, sramPath string) {
	h, m := startMenusHeadlessROM(t, romPath, sramPath)
	toFileSelect(t, h, m)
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
		compareScreen(t, h, step.name, s, m.e.a.fileSelectSteps == 0)
		if t.Failed() {
			return
		}
	}
}

// A door or overworld randomizer's file select (z3randomizer's, on JP 1.0) shows the file's items, bottles,
// pendants, crystals, equipment and its long name from the save. A file is written into the cart's SRAM with a good
// checksum and the game reset to its file select. Skipped unless ALTTP_RANDO_ROM names such a ROM.
func TestFileSelectRandoMatchesGame(t *testing.T) {
	romPath := os.Getenv("ALTTP_RANDO_ROM")
	if romPath == "" {
		t.Skip("ALTTP_RANDO_ROM not set")
	}
	sramPath := filepath.Join(t.TempDir(), "rando.srm")
	if err := os.WriteFile(sramPath, make([]byte, 0x8000), 0o644); err != nil {
		t.Fatal(err)
	}
	h, m := startMenusHeadlessROM(t, romPath, sramPath)
	toFileSelect(t, h, m)

	// a file made the game's way (the name entry, or the name the ROM forces), until the game starts:
	press := func(k string) {
		h.Do("input 1 %s", k)
		h.Do("frame 3")
		h.Do("input 1")
		h.Do("frame 12")
	}
	press("a")
	h.Do("frame 60")
	// the name entry: a character, then START, which ends it in the US version and in the JP version takes the
	// cursor to END, which A ends it with:
	press("a")
	press("start")
	press("a")
	for i := 0; i < 600 && h.Read(0x7E0010, 1)[0] <= 0x04; i++ {
		h.Do("frame 1")
	}
	if b := h.Read(0x7003E1, 2); binary.LittleEndian.Uint16(b) != 0x55AA && binary.LittleEndian.Uint16(h.Read(0x7003E5, 2)) != 0x55AA {
		if os.Getenv("SCREENSHOT") != "" {
			h.Do("screenshot %s", os.Getenv("SCREENSHOT"))
		}
		t.Fatalf("no file made (module $%02x $%02x)", h.Read(0x7E0010, 1)[0], h.Read(0x7E0011, 1)[0])
	}
	// its items and the long name, with z3randomizer's checksum (which adds up its save data at $500-$14FF too):
	sram := h.Read(0x700000, 0x1500)
	was := bytes.Clone(sram)
	if !bytes.Contains(m.rom, randoValidateSRAM) {
		t.Skip("not a z3randomizer ROM: no ValidateSRAM")
	}
	// sword, shield, mail, bow, boomerang, hookshot, bombs, powder, fire rod, lamp, hammer, flute, book, cape, the
	// hearts, rupees, arrows, pendants and crystals, what z3randomizer tracks, and its count at $470:
	for o, v := range map[int]byte{0x340: 3, 0x341: 2, 0x342: 1, 0x343: 10, 0x344: 2, 0x345: 1, 0x34A: 1,
		0x34B: 1, 0x34C: 3, 0x34E: 1, 0x352: 1, 0x359: 2, 0x35A: 2, 0x35B: 1, 0x354: 1, 0x355: 1, 0x356: 1,
		0x357: 1, 0x35C: 3, 0x35D: 6, 0x36C: 0x60, 0x36D: 0x58, 0x360: 0x2C, 0x361: 0x01, 0x362: 0x2C, 0x363: 0x01,
		0x374: 0x05, 0x37A: 0x45, 0x377: 30, 0x38C: 0xD4, 0x38E: 0x40, 0x470: 7} {
		sram[o] = v
	}
	for i := 0; i < 12; i++ {
		binary.LittleEndian.PutUint16(sram[0x500+i*2:], 0x20+uint16(i))
	}
	binary.LittleEndian.PutUint16(sram[0x4FE:], 0x5A5A-randoSaveSum(sram))
	for i := 0; i < len(sram); i += 0x40 {
		if !bytes.Equal(sram[i:i+0x40], was[i:i+0x40]) {
			h.Do("write $%06x %x", 0x700000+i, sram[i:i+0x40])
		}
	}
	h.Do("reset")
	toFileSelect(t, h, m)
	h.Do("frame 20")

	st := fileSelectState(h)
	t.Logf("module $%02x $%02x cursors % x", st.Module, st.SubModule, st.Cursors)
	s, err := m.FileSelect(st)
	if err != nil {
		t.Fatal(err)
	}
	h.Do("frame 1")
	if os.Getenv("SCREENSHOT") != "" {
		h.Do("screenshot %s", os.Getenv("SCREENSHOT"))
	}
	// bsnes-headless can't read the PPU's registers; z3randomizer's AltBufferTable has BG3 use BG1's chrs, where
	// its font is (and the chrs compared are those at these bases):
	if s.BG12NBA != 0x22 || s.BG34NBA != 0x02 {
		t.Errorf("rando: BG12NBA $%02x, BG34NBA $%02x; want $22, $02", s.BG12NBA, s.BG34NBA)
	}
	compareScreen(t, h, "rando", s, m.e.a.fileSelectSteps == 0)
}
