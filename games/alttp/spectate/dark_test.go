package spectate

import (
	"o2/games/alttp/underworldmap"
	"os"
	"testing"
	"time"
)

// A dark room subtracts the fixed colour from BG1, BG2, the backdrop and sprites of palettes 4-7; with the lamp and
// no torch lit, the cone on BG1 (the PPU's, the room's Layers.BG2) lights what it covers.
func TestComposeDark(t *testing.T) {
	var cgram [0x100]uint16
	cgram[0] = 0x0014 // backdrop: red 20
	cgram[1] = 0x0014 // the PPU's BG2 (Layers.BG1): red 20
	cgram[2] = 0x0000 // the cone: black, so nothing is subtracted
	l := underworldmap.NewViewLayers()
	var sp spritePlane
	pix := make([]byte, FramePixels)
	red := func(i int) uint8 { return pix[i*4] >> 3 }
	// pixel 0 BG2, 1 BG2 under the cone, 2 a sprite of palette 0, 3 a sprite of palette 7 (Link's), 4 the backdrop
	// under the cone:
	l.BG1Lo.Pix[0], l.BG1Lo.Pix[1] = 1, 1
	l.BG2Lo.Pix[1], l.BG2Lo.Pix[4] = 2, 2
	sp[2] = spriteOpaque | 2<<spritePrioShift | 0x0014
	sp[3] = spriteOpaque | spriteMath | 2<<spritePrioShift | 0x0014
	room := &underworldmap.Scene{Wrap: true, LightsOut: true}
	for _, c := range []struct {
		name string
		d    darkness
		want []uint8
	}{
		{"no lamp", darkness{on: true}, []uint8{0, 0, 20, 0, 0}},
		{"lamp", darkness{on: true, lamp: true}, []uint8{0, 20, 20, 0, 20}},
		{"lamp, a torch", darkness{on: true, lamp: true, torches: 1}, []uint8{12, 12, 20, 12, 12}},
		{"no lamp, 3 torches", darkness{on: true, torches: 3}, []uint8{20, 20, 20, 20, 20}},
	} {
		sc := c.d.apply(screensOf(room), 0)
		compose(pix, l, &sp, &cgram, sc, &LinearRamp)
		for i, want := range c.want {
			if got := red(i); got != want {
				t.Errorf("%s: pixel %d: red %d; want %d", c.name, i, got, want)
			}
		}
	}
}

// Link's house ($104) is dark until the uncle leaves (progress flag $10), and the lamp is the player's.
func TestDarknessOf(t *testing.T) {
	h := NewHub(testROM(t), nil)
	r := testRoster(time.Now())
	house := r.Player("house")
	house.SRAM[0x3C5] = 1
	key := underworldmap.RoomKey(house.Room(), uint8(house.DungeonEntrance), house.SRAM)
	var scene *underworldmap.Scene
	waitFor(t, "the house", func() bool {
		s, ready, err := h.loader.Scene(key, house.SRAM)
		if err != nil {
			t.Fatal(err)
		}
		scene = s
		return ready
	})
	if !scene.LightsOut {
		t.Fatalf("the house isn't dark")
	}
	if d := darknessOf(scene, r, house, nil); !d.on || d.lamp || d.cone() {
		t.Errorf("dark house without the lamp: %+v", d)
	}
	house.SRAM[sramLamp] = 1
	if d := darknessOf(scene, r, house, nil); !d.cone() {
		t.Errorf("dark house with the lamp: %+v", d)
	}
	house.TorchesValid, house.TorchesLit = true, 0x0003
	if d := darknessOf(scene, r, house, nil); d.cone() || d.torches != 2 {
		t.Errorf("dark house with 2 torches: %+v", d)
	}
	house.SRAM[sramProgressFlags] = 0x10
	if d := darknessOf(scene, r, house, nil); d.on {
		t.Errorf("house lit after the uncle left: %+v", d)
	}
}

// The cone's scroll when the player doesn't send BG1's: OrientLampLightCone's, for Link facing down, in the PPU's 16
// bits (the room's tilemaps repeat every 512 pixels).
func TestLampConeScroll(t *testing.T) {
	// Link $77 right of and $58 below the screen's top left: BG1 is $100 to the right, and the cone's top 2 lines
	// above (the 64 + 52 - 2 down that the clamp leaves at 62, less 64):
	bx, by := lampConeScroll(0x0800, 0x2000, 0x0877, 0x2058, 1)
	if bx&0x1FF != 0x100 || by&0x1FF != 0x1FE {
		t.Errorf("bx $%x by $%x", bx, by)
	}
}

// In a randomizer's ROM the lamp's cone is z3randomizer's LampCheck's: in the sewers ($040C = 0) without the lamp too,
// with the seed's LampConeSewers on (the ALTTPR ROM's is).
func TestDarknessOf_RandomizerLampCheck(t *testing.T) {
	rom, err := os.ReadFile("../alttpr - NoGlitches-standard-ganon_ry08z8Q5y5.sfc")
	if err != nil {
		t.Skipf("ROM not available: %v", err)
	}
	h := NewHub(rom, nil)
	var menus *underworldmap.Menus
	waitFor(t, "the menus' emulator", func() bool { menus = h.menus(); return menus != nil })
	r := testRoster(time.Now())
	p := r.Player("house")
	scene := &underworldmap.Scene{Wrap: true, LightsOut: true, Room: 0x0002}
	p.Dungeon = 0x00
	if d := darknessOf(scene, r, p, menus); !d.cone() {
		t.Errorf("the sewers without the lamp: expected the cone; got %+v", d)
	}
	p.Dungeon = 0x08
	if d := darknessOf(scene, r, p, menus); d.cone() {
		t.Errorf("another dungeon without the lamp: expected no cone; got %+v", d)
	}
	p.SRAM[sramLamp] = 1
	if d := darknessOf(scene, r, p, menus); !d.cone() {
		t.Errorf("another dungeon with the lamp: expected the cone; got %+v", d)
	}
}
