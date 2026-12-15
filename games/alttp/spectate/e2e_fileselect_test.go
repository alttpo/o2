package spectate

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The file select's screens drawn by a view are the emulator's pixel for pixel: the menu, copying a file, erasing one
// and naming one, from the player's cursors and save files as o2 sends them.
func TestEndToEndFileSelect(t *testing.T) { e2eEachROM(t, testEndToEndFileSelect) }

func testEndToEndFileSelect(t *testing.T) {
	h := startHeadless(t)
	rom := e2eROMData(t)
	hub := NewHub(rom, nil)
	for deadline := time.Now().Add(20 * time.Second); hub.menus() == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the menus' emulator never came")
		}
	}
	dir := t.TempDir()
	// the menu is submodule $05, $04 in JP 1.0 and the randomizers built on it (which have a submodule less):
	// and a file's in-use mark ($55AA) is at $3E1 there, $3E5 in US (underworldmap's saveMark):
	menu, saveMark := uint8(0x05), uint32(0x3E5)
	if rom[0x7FD9] == 0x00 && rom[0x7FDB] == 0 {
		menu, saveMark = 0x04, 0x3E1
	}
	h.Do("frame 200")
	for i := 0; i < 60; i++ {
		if b := h.Read(0x7E0010, 2); b[0] == 0x01 && b[1] == menu {
			break
		}
		h.Do("input 1 start")
		h.Do("frame 4")
		h.Do("input 1")
		h.Do("frame 20")
	}
	press := func(k string) {
		h.Do("input 1 %s", k)
		h.Do("frame 3")
		h.Do("input 1")
		h.Do("frame 12")
	}
	// toEmpty, at the file menu, moves the cursor up to the first empty file and picks it, for naming; which file is
	// empty depends on the save and on what the steps before erased, and VT's menu offers only file 1 and erasing (its
	// copy steps erase file 1, and its name step's first A already names it):
	toEmpty := func(step string) {
		if h.Read(0x7E0010, 1)[0] != 0x01 {
			return
		}
		empty := -1
		for k := 0; k < 3 && empty < 0; k++ {
			if b := h.Read(0x700000+uint32(k)*0x500+saveMark, 2); b[0] != 0xAA || b[1] != 0x55 {
				empty = k
			}
		}
		if empty < 0 {
			t.Fatalf("%s: the save %s has no empty file to name", step, e2eSRAM)
		}
		for i := 0; i < 5 && h.Read(0x7E00C8, 1)[0] != uint8(empty); i++ {
			press("up")
		}
		if c := h.Read(0x7E00C8, 1)[0]; c != uint8(empty) {
			t.Fatalf("%s: the cursor is at %d, not at the empty file %d", step, c, empty)
		}
		press("a")
	}
	rd := newRenderer(hub)
	rd.ramp = &LinearRamp
	for _, step := range []struct {
		name string
		keys []string
	}{
		{"menu", nil},
		{"menu_cursor", []string{"down"}},
		{"copy", []string{"down", "down", "a"}},
		{"copy_target", []string{"a"}},
		{"copy_confirm", []string{"a"}},
		{"back", []string{"down", "a"}},
		{"erase", []string{"down", "down", "down", "down", "a"}},
		{"erase_confirm", []string{"a"}},
		{"name", []string{"down", "a", "empty"}},
		{"name_typed", []string{"a", "right", "right", "a", "down", "a"}},
	} {
		for _, k := range step.keys {
			if k == "empty" {
				toEmpty(step.name)
			} else {
				press(k)
			}
		}
		h.Do("frame 20")
		b := h.Read(0x7E0000, 0x100)
		now := time.Now()
		p := &PlayerSnapshot{Name: "p", Module: b[0x10], SubModule: b[0x11], SubSubModule: b[0xB0], Updated: now}
		m := &MenuSnapshot{FileSelectAt: now, SaveFilesAt: now, NameScroll: h.U16(0x7E0630), NameSlot: h.U16(0x7E0200)}
		copy(m.Cursors[:], b[0xC8:])
		copy(m.NameEntry[:], h.Read(0x7E0B10, 7))
		// the parts of the files o2 sends (menuSaveFileSpans, and z3randomizer's file name, menuSaveFileName):
		m.SaveFiles = make([]byte, 3*0x500)
		spans := [][2]int{{0x500, 24}}
		for k := 0; k < 3; k++ {
			for _, s := range [][2]int{{0x340, 0x50}, {0x3D9, 14}, {0x401, 6}, {0x470, 1}} {
				spans = append(spans, [2]int{k*0x500 + s[0], s[1]})
			}
		}
		for _, s := range spans {
			copy(m.SaveFiles[s[0]:], h.Read(0x700000+uint32(s[0]), s[1]))
		}
		p.Menu = m
		frame := int(b[0x1A])
		rd.frameAt = func(time.Time) int { return frame }
		h.Do("frame 1")
		path := filepath.Join(dir, "screen.bmp")
		h.Do("screenshot %s", path)
		emu, err := readBMP(path)
		if err != nil {
			t.Fatal(err)
		}
		r := &Roster{Players: []*PlayerSnapshot{p}}
		buf := make([]byte, FrameSize)
		if st := rd.render(buf, r, "p", now); st != StatusOK {
			t.Fatalf("%s: status %d (module $%02x/$%02x)", step.name, st, p.Module, p.SubModule)
		}
		pix := buf[FrameHeaderSize:]
		diff := 0
		out := image.NewNRGBA(image.Rect(0, 0, 512, 224))
		for y := 0; y < 224; y++ {
			for x := 0; x < 256; x++ {
				e := emu.NRGBAAt(x, y)
				o := pix[(y*256+x)*4:]
				out.SetNRGBA(x, y, e)
				out.SetNRGBA(256+x, y, color.NRGBA{R: o[0], G: o[1], B: o[2], A: 0xFF})
				if e.R>>3 != o[0]>>3 || e.G>>3 != o[1]>>3 || e.B>>3 != o[2]>>3 {
					diff++
				}
			}
		}
		if d := os.Getenv("O2_E2E_OUT"); d != "" {
			f, _ := os.Create(filepath.Join(d, "fileselect_"+step.name+".png"))
			_ = png.Encode(f, out)
			_ = f.Close()
		}
		share := float64(diff) / (256 * 224)
		t.Logf("%s: module $%02x $%02x: %.2f%% of pixels differ", step.name, p.Module, p.SubModule, share*100)
		if share > 0 {
			t.Errorf("%s: %s", step.name, fmt.Sprintf("%.2f%% of pixels differ from the emulator's", share*100))
		}
	}
}
