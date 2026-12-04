package spectate

import (
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"testing"
	"time"
)

// setHUDFromEmulator gives hub the HUD's graphics as the emulator's VRAM and CGRAM have them.
func (h *headless) setHUDFromEmulator(hub *Hub) {
	chr := make([]byte, 0, HUDChrSize)
	for _, w := range h.VRAM(0x7000, HUDChrSize/2) {
		chr = binary.LittleEndian.AppendUint16(chr, w)
	}
	var pal [HUDPaletteLen]uint16
	for i, l := range h.Exec(`for (uint k = 0; k < 32; k++) message(fmtHex(ppu::cgram[k], 4));`) {
		w, _ := strconv.ParseUint(l, 16, 16)
		pal[i] = uint16(w)
	}
	hub.SetHUD(chr, pal)
}

// menuSnapshot is snapshot with the BG scroll and the menu state a watched o2 player sends.
func (h *headless) menuSnapshot() *PlayerSnapshot {
	p := h.snapshot()
	p.BG1XOffs = int16(h.U16(0x7E00E0) - h.U16(0x7E011A))
	p.BG1YOffs = int16(h.U16(0x7E00E6) - h.U16(0x7E011C))
	p.BG3XOffs, p.BG3YOffs = int16(h.U16(0x7E00E4)), int16(h.U16(0x7E00EA))
	p.BGOffsValid = true
	p.HUDItem, p.HUDItemValid = h.Read(0x7E0202, 1)[0], true
	now := time.Now()
	m := &MenuSnapshot{Dungeon: h.U16(0x7E040C), ItemAt: now, TextAt: now}
	copy(m.Item[:], h.Read(0x7E0200, 8))
	copy(m.Text[:], h.Read(0x7E1CD0, 0x25))
	m.TextParent = h.textParent
	p.Menu = m
	return p
}

// The item menu and a dialog drawn by a view are the emulator's pixel for pixel, the HUD and BG3 on, the sprites off.
func TestEndToEndMenus(t *testing.T) { e2eEachROM(t, testEndToEndMenus) }

func testEndToEndMenus(t *testing.T) {
	h := startHeadless(t)
	h.hud = true
	hub := NewHub(e2eROMData(t), nil)
	if hub.menus() == nil {
		for deadline := time.Now().Add(20 * time.Second); hub.menus() == nil; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the menus' emulator never came")
			}
		}
	}
	dir := t.TempDir()
	h.ALTTPPlaying()
	h.setHUDFromEmulator(hub)
	h.warpArea(0x2C, 0x0100, 0x0100, map[uint32]uint8{0x7EF3C5: 2, 0x7EF340: 2, 0x7EF343: 5, 0x7EF34F: 1,
		0x7EF35C: 3, 0x7EF374: 4, 0x7EF359: 1, 0x7EF35A: 1})
	h.Do("write $7e0202 01")
	// the item menu opened and closed, which rebuilds the HUD with the item selected:
	for i := 0; i < 2; i++ {
		h.Do("input 1 start")
		h.Do("frame 4")
		h.Do("input 1")
		for k := 0; k < 60; k++ {
			h.Do("frame 4")
			if m, _ := h.module(); (m == 0x0E) == (i == 0) && h.Read(0x7E0011, 1)[0] == 0 {
				break
			}
		}
	}
	h.ALTTPWaitPlaying()

	// one view throughout, which follows the player's text as views do (a choice of item, which the game only draws
	// in the box once the player changed it, is drawn by the presses the view saw):
	var rd *renderer
	check := func(name string) {
		t.Helper()
		var p *PlayerSnapshot
		anim := 0
		emu := h.screenAfter(dir, false, false, func() { p, anim = h.menuSnapshot(), h.animFrame() })
		if rd == nil {
			rd = benchRenderer(t, hub, &Roster{Players: []*PlayerSnapshot{p}, Sectors: []uint32{p.Sector()}, MultiSector: true}, p.Name)
			rd.noHUD = hub.hud.Load() == nil
			rd.noObjects = true
			rd.ramp = &LinearRamp
		}
		// the text where the player's is, without the frames the view would draw on by itself since the last check:
		rd.textFrame = math.MaxInt
		share := compareRendered(t, rd, p, emu, name, &h.ignore, anim)
		t.Logf("%s: %.2f%% of pixels differ", name, share*100)
		if share > 0 {
			t.Errorf("%s: %.2f%% of pixels differ from the emulator's", name, share*100)
		}
	}

	// the item menu coming down, down, and the bottle menu:
	h.Do("input 1 start")
	h.Do("frame 2")
	h.Do("input 1")
	for k := 0; k < 4; k++ {
		h.Do("frame 3")
		check(fmt.Sprintf("menu_opening_%d", k))
	}
	for k := 0; k < 60 && h.Read(0x7E0200, 1)[0] != 4; k++ {
		h.Do("frame 2")
	}
	check("menu_open")
	h.Do("frame 9")
	check("menu_open_later")
	h.Do("input 1 start")
	h.Do("frame 2")
	h.Do("input 1")
	h.Do("frame 6")
	check("menu_closing")
	h.ALTTPWaitPlaying()

	// a dialog as an NPC starts one, drawn on, then scrolled after going on:
	h.Do("write $7e1cf0 8800")
	// the message the choices are made in, as o2 keeps it:
	h.textParent = 0x0088
	h.Do("write $7e010c %02x", h.Read(0x7E0010, 1)[0])
	h.Do("write $7e1cd8 00")
	h.Do("write $7e0011 02")
	h.Do("write $7e0010 0e")
	// (the game stops the animated BG tiles during a dialog, while views go on animating them: compared are the box's
	// rows, from the 17th tile row down)
	for i := 0; i < 17*8*256; i++ {
		h.ignore[i] = true
	}
	// settled: drawn to the choice, then after each change of it:
	settle := func() {
		last := uint16(0xFFFF)
		for k, still := 0, 0; k < 200 && still < 10; k++ {
			h.Do("frame 1")
			if pos := h.U16(0x7E1CD9); h.Read(0x7E1CD4, 1)[0] == 3 && pos == last {
				still++
			} else {
				last, still = pos, 0
			}
		}
	}
	for k, key := range []string{"", "down", "up", "down"} {
		if key != "" {
			h.Do("input 1 %s", key)
			h.Do("frame 2")
			h.Do("input 1")
		}
		settle()
		check(fmt.Sprintf("text_%d_%s", k, key))
	}
	h.ignore = [256 * 224]bool{}
}
