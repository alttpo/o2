package underworldmap

import (
	"fmt"
	"os"
	"testing"
)

// TestLampCone runs z3randomizer's LampCheck: the sewers ($040C = 0) show the cone without the lamp if the seed's
// LampConeSewers (ALTTPR) or LampCone (Door Randomizer), both at $B0:8038, is 1, other dungeons only with the lamp; the
// vanilla game has no LampCheck.
func TestLampCone(t *testing.T) {
	for _, c := range []struct {
		file string
		ok   bool
	}{
		{"../alttp-jp-vanilla.sfc", false},
		{"../alttpr - NoGlitches-standard-ganon_ry08z8Q5y5.sfc", true},
		{"../DR_433935650_IAAAAgA4OAAAAAA=.sfc", true},
	} {
		t.Run(c.file, func(t *testing.T) {
			rom, err := os.ReadFile(c.file)
			if err != nil {
				t.Skipf("ROM not available: %v", err)
			}
			for _, sewers := range []uint8{0, 1} {
				if c.ok {
					rom[0x180038] = sewers
				}
				t.Run(fmt.Sprintf("sewers %d", sewers), func(t *testing.T) { testLampCone(t, rom, c.ok, sewers != 0) })
			}
		})
	}
}

func testLampCone(t *testing.T, rom []byte, found, sewers bool) {
	m, err := NewMenus(rom)
	if err != nil {
		t.Fatal(err)
	}
	sram := make([]byte, 0x500)
	if _, ok := m.LampCone(sram, 0); ok != found {
		t.Fatalf("expected LampCheck found %v; got %v", found, ok)
	}
	if !found {
		return
	}
	for _, k := range []struct {
		lamp    uint8
		dungeon uint16
		cone    bool
	}{
		{0, 0x00, sewers},
		{0, 0x08, false},
		{1, 0x08, true},
		{1, 0x00, true},
		{0, 0xFF, false},
	} {
		sram[0x34A] = k.lamp
		if cone, _ := m.LampCone(sram, k.dungeon); cone != k.cone {
			t.Errorf("lamp %d dungeon $%02X: expected cone %v; got %v", k.lamp, k.dungeon, k.cone, cone)
		}
	}
}
