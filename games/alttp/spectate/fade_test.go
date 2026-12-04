package spectate

import (
	"fmt"
	"o2/games/alttp/underworldmap"
	"os"
	"testing"
	"time"
)

// A player entering a house: the iris closes on the area (module $0F), the room loads with the screen blank ($06)
// and the player already in it, and the iris opens on the room ($07 $0F). The view fades the area out with the player
// where they were, shows black, and fades the room in.
func TestFadeState(t *testing.T) {
	var f fadeState
	t0 := time.Now()
	area := &PlayerSnapshot{Name: "p", Module: 0x09, Location: 0x18, X: 0x278, Y: 0x888}
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	check := func(p *PlayerSnapshot, ms int, want *PlayerSnapshot, kind fadeKind, lo, hi float64) {
		t.Helper()
		show, k, b, _ := f.update(p, at(ms))
		if show != want || k != kind || b < lo || b > hi {
			t.Errorf("at %d ms, module $%02x $%02x: shows %+v, fade %d, brightness %.2f; want %+v, %d, %.2f-%.2f",
				ms, p.Module, p.SubModule, show.Location, k, b, want.Location, kind, lo, hi)
		}
	}
	check(area, 0, area, fadeNone, 1, 1)
	closing := *area
	closing.Module = 0x0F
	check(&closing, 100, &closing, fadeOut, 1, 1)
	check(&closing, 400, &closing, fadeOut, 0.4, 0.6)
	// the room loads with the player in it, the screen blank:
	loading := &PlayerSnapshot{Name: "p", Module: 0x06, Location: 0x010102}
	check(loading, 700, area, fadeBlack, 0, 0)
	opening := &PlayerSnapshot{Name: "p", Module: 0x07, SubModule: 0x0F, Location: 0x010102}
	check(opening, 900, opening, fadeIn, 0, 0)
	check(opening, 1200, opening, fadeIn, 0.4, 0.6)
	room := &PlayerSnapshot{Name: "p", Module: 0x07, Location: 0x010102}
	check(room, 1500, room, fadeNone, 1, 1)

	// the screen blanks while it scrolls in a mosaic transition, holding the area left even once the player reports
	// the next one:
	woods := &PlayerSnapshot{Name: "p", Module: 0x09, Location: 0x00}
	check(woods, 2000, woods, fadeNone, 1, 1)
	out := &PlayerSnapshot{Name: "p", Module: 0x09, SubModule: 0x0D, Location: 0x00}
	check(out, 2100, out, fadeOut, 1, 1)
	blank := &PlayerSnapshot{Name: "p", Module: 0x09, SubModule: 0x14, Location: 0x02}
	check(blank, 2700, woods, fadeBlack, 0, 0)
}

func TestFindDoorOpenTiles(t *testing.T) {
	for _, c := range []struct {
		rom         string
		left, right uint16
	}{
		{"../../../../alttp-us.sfc", 0x0DA4, 0x0DA6},
		{"../../../../alttp-jp.sfc", 0x0D9E, 0x0DA0},
	} {
		rom, err := os.ReadFile(c.rom)
		if err != nil {
			t.Log(err)
			continue
		}
		if l, r := findDoorOpenTiles(rom); l != c.left || r != c.right {
			t.Errorf("%s: open door $%04x $%04x; want $%04x $%04x", c.rom, l, r, c.left, c.right)
		}
	}
}

// Walking into a house in Kakariko ($18): the game draws its door open, without logging it, and closes the iris; the
// view finds the same door under Link and opens it with the same tiles.
func TestEndToEndDoorOpens(t *testing.T) {
	h := startHeadless(t)
	hub := NewHub(e2eROMData(t), nil)
	h.ALTTPPlaying()
	h.warpArea(0x18, 0x272, 0x2B0, map[uint32]uint8{0x7EF3C5: 3})
	h.Do("frame 20")
	h.Do("input 1 up")
	for i := 0; ; i++ {
		if m, _ := h.module(); m == 0x0F {
			break
		}
		if i == 120 {
			t.Fatal("Link never went in")
		}
		h.Do("frame 1")
	}
	scene, err := hub.loader.LoadArea(0x18, h.snapshot().SRAM)
	if err != nil {
		t.Fatal(err)
	}
	// every frame of the iris, as Link goes on walking:
	frames := 0
	for ; ; frames++ {
		p := h.snapshot()
		if p.Module != 0x0F {
			break
		}
		pos, ok := doorUnderLink(scene, p.X, p.Y)
		if !ok {
			t.Fatalf("no door under Link at (%04x,%04x)", p.X, p.Y)
		}
		left, right := h.U16(0x7E2000+uint32(pos)), h.U16(0x7E2002+uint32(pos))
		if left != hub.doorLeft || right != hub.doorRight {
			t.Fatalf("the game has $%04x $%04x at $%04x; the view would draw $%04x $%04x", left, right, pos,
				hub.doorLeft, hub.doorRight)
		}
		if scene.Map16[pos/2] == left {
			t.Fatalf("the area loads with the door at $%04x open", pos)
		}
		h.Do("frame 1")
	}
	h.Do("input 1")
	t.Logf("the door was found in all %d frames of the iris", frames)
}

// Scrolling from the desert ($30) into the area east of its south half ($3A), which keeps the desert's sand colours
// (it doesn't load that part of the palette): the view draws the screen in them, as the game does.
func TestEndToEndDesertPalette(t *testing.T) {
	h := startHeadless(t)
	hub := NewHub(e2eROMData(t), nil)
	dir := t.TempDir()
	h.ALTTPPlaying()
	h.warpArea(0x30, 0x3C0, 0x300, map[uint32]uint8{0x7EF3C5: 3})
	h.Do("frame 30")
	var p *PlayerSnapshot
	anim := 0
	emu := h.screenAfter(dir, true, false, func() { p, anim = h.snapshot(), h.animFrame() })
	left := p.Location
	r := &Roster{Players: []*PlayerSnapshot{p}, Sectors: []uint32{p.Sector()}, MultiSector: true}
	rd := benchRenderer(t, hub, r, p.Name)
	rd.noSub, rd.ramp = true, &LinearRamp
	if share := compareRendered(t, rd, p, emu, "desert", &h.ignore, anim); share > 0 {
		t.Errorf("desert: %.2f%% of pixels differ", share*100)
	}
	// the next area loaded, so that the view shows it from the first frame that scrolls:
	for deadline := time.Now().Add(20 * time.Second); ; {
		if _, ready, _ := rd.scene(p, 0x3A); ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("area $3A never loaded")
		}
		time.Sleep(time.Millisecond)
	}
	h.Do("input 1 right")
	for i := 0; i < 200; i++ {
		if m, sub := h.module(); m == 0x09 && sub != 0 {
			break
		}
		h.Do("frame 2")
	}
	h.Do("input 1")
	for i := 0; i < 12; i++ {
		h.Do("frame 3")
		emu := h.screenAfter(dir, true, false, func() { p, anim = h.snapshot(), h.animFrame() })
		if !isInScreenTransition(p.Module, p.SubModule) {
			break
		}
		p.Location = left
		share := compareRendered(t, rd, p, emu, fmt.Sprintf("desert-scrolling-%d", i), &h.ignore, anim)
		t.Logf("scrolling %d: scroll (%04x,%04x): %.2f%% of pixels differ", i, uint16(p.XOffs), uint16(p.YOffs),
			share*100)
		// the game writes the next area's tiles to VRAM a column or so behind the scroll:
		if share > 8.0/underworldmap.ViewWidth {
			t.Errorf("scrolling %d: %.2f%% of pixels differ from the emulator's", i, share*100)
		}
	}
}

// A player using the mirror in the dark world's Village of Outcasts ($58; module $09 submodule $23) reports that area
// until the warp is nearly over, then the light world's Kakariko ($18). The view washes the village out to white on
// the frames the game does, lag included, then brings Kakariko in from white; a warp tile is the same.
func TestFadeState_Warp(t *testing.T) {
	var f fadeState
	t0 := time.Now()
	at := func(frames float64) time.Time { return t0.Add(time.Duration(frames * float64(time.Second) / 60)) }
	dark := &PlayerSnapshot{Name: "p", Module: 0x09, Location: 0x58}
	warping := &PlayerSnapshot{Name: "p", Module: 0x09, SubModule: 0x23, SubSubModule: 2, Location: 0x58}
	sampled := &PlayerSnapshot{Name: "p", Module: 0x09, SubModule: 0x23, SubSubModule: 3, Location: 0x18}
	f.update(dark, at(-1))
	for _, c := range []struct {
		p        *PlayerSnapshot
		frames   float64
		loc      uint32
		up, down int
	}{
		{warping, 0, 0x58, 0, 0},
		{warping, 7, 0x58, 0, 0},
		{warping, 8, 0x58, 1, 0},
		{warping, 10, 0x58, 2, 0},
		{warping, 58, 0x58, 26, 0},
		{warping, 64, 0x58, 26, 0},
		{warping, 65, 0x58, 27, 0},
		{warping, 94, 0x58, 31, 0},
		{warping, 120, 0x58, 31, 0},
		{warping, 121, 0x18, 31, 1},
		{warping, 147, 0x18, 31, 6},
		{sampled, 178, 0x18, 31, 21},
		{sampled, 197, 0x18, 31, 31},
		{sampled, 240, 0x18, 31, 31},
	} {
		show, k, b, w := f.update(c.p, at(c.frames))
		if show.Location != c.loc || k != fadeWarp || b != 1 || w != (wash{c.up, c.down}) {
			t.Errorf("at frame %v: shows $%02x, fade %d, brightness %.2f, wash %+v; want $%02x, %d, 1, {%d %d}",
				c.frames, show.Location, k, b, w, c.loc, fadeWarp, c.up, c.down)
		}
	}
	if show, k, _, w := f.update(&PlayerSnapshot{Name: "p", Module: 0x09, Location: 0x18}, at(250)); show.Location != 0x18 || k != fadeNone || w != (wash{}) {
		t.Errorf("after the warp: shows $%02x, fade %d, wash %+v", show.Location, k, w)
	}

	// the wash: up toward white, then down from white to the new colors; the HUD's colors and sprite palette 5's
	// second half are left alone, and the backdrop follows color $20:
	var cg [0x100]uint16
	cg[0x20], cg[0x21], cg[0x05], cg[0xD9] = 0x0421, 0x7C00, 0x1234, 0x0001
	up := cg
	wash{up: 4}.apply(&up)
	if up[0x20] != 0x14A5 || up[0x21] != 0x7C84 || up[0x05] != 0x1234 || up[0xD9] != 0x0001 || up[0] != up[0x20] {
		t.Errorf("up 4: $%04x $%04x $%04x $%04x $%04x", up[0x20], up[0x21], up[0x05], up[0xD9], up[0])
	}
	down := cg
	wash{up: 31, down: 2}.apply(&down)
	if down[0x20] != 0x77BD || down[0x21] != 0x7FBD {
		t.Errorf("down 2: $%04x $%04x", down[0x20], down[0x21])
	}
	white := cg
	wash{up: 31}.apply(&white)
	if white[0x20] != 0x7FFF || white[0x80] != 0x7FFF {
		t.Errorf("up 31: $%04x $%04x", white[0x20], white[0x80])
	}
}
