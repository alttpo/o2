package spectate

import (
	"os"
	"strconv"
	"testing"

	"o2/games/alttp/underworldmap"
)

// hudTestSave is save data with items, hearts, magic, rupees, bombs, arrows and keys for the HUD tests.
func hudTestSave(rupees int, bottle uint8) []byte {
	s := make([]byte, 0x500)
	for i := 0; i < 20; i++ {
		s[sramItems+i] = 1
	}
	s[sramItems] = 2 // the bow and arrows
	s[sramBottleIndex] = 1
	s[sramBottles] = bottle
	s[sramRupeesShown], s[sramRupeesShown+1] = uint8(rupees), uint8(rupees>>8)
	s[0x360], s[0x361] = uint8(rupees), uint8(rupees>>8)
	s[sramBombs] = 7
	s[sramArrows] = 23
	s[sramHealthMax] = 0x50
	s[sramHealth] = 0x2C
	s[sramMagic] = 0x48
	s[sramKeys] = 0xFF
	return s
}

// TestHUDFromROM_Vanilla: the HUD the ROM's RebuildHUD builds in the menus' emulator is the one hudTilemap builds
// (which TestEndToEndHUD compares with the game's), on the US and JP ROMs.
func TestHUDFromROM_Vanilla(t *testing.T) {
	for _, path := range testROMs {
		t.Run(path, func(t *testing.T) {
			rom, err := os.ReadFile(path)
			if err != nil {
				t.Skipf("ROM not available: %v", err)
			}
			m, err := underworldmap.NewMenus(rom)
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range []struct {
				rupees  int
				item    uint8
				bottle  uint8
				keys    uint8
				quarter uint8
			}{
				{0, 0, 0, 0xFF, 0},
				{123, 1, 0, 0xFF, 1},
				{999, 16, 3, 2, 0},
				{45, 16, 7, 0, 0},
				{8, 12, 0, 9, 2},
			} {
				s := hudTestSave(c.rupees, c.bottle)
				s[sramKeys] = c.keys
				s[sramMagicConsumption] = c.quarter
				got, err := m.HUD(underworldmap.HUDState{SRAM: s, Item: c.item, Dungeon: 0xFF})
				if err != nil {
					t.Fatal(err)
				}
				k := hudKey{item: c.item}
				copy(k.sram[:], s[sramItems:sramHUDEnd])
				want := hudTilemap(&k)
				for i := 0; i < underworldmap.HUDWords; i++ {
					if got[i] != want[i] {
						t.Errorf("rupees %d item %d: word %d (%d,%d): ROM $%04X, hudTilemap $%04X", c.rupees, c.item, i,
							i%hudCols, i/hudCols, got[i], want[i])
					}
				}
			}
		})
	}
}

// TestHUDFromROM_Randomizer: a z3randomizer ROM's HUD shows the rupees with 4 digits and its own icons for the potions
// in bottles, which hudTilemap, a copy of the vanilla routine, doesn't.
func TestHUDFromROM_Randomizer(t *testing.T) {
	rom, err := os.ReadFile("../alttpr - NoGlitches-standard-ganon_ry08z8Q5y5.sfc")
	if err != nil {
		t.Skipf("ROM not available: %v", err)
	}
	m, err := underworldmap.NewMenus(rom)
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.HUD(underworldmap.HUDState{SRAM: hudTestSave(1234, 3), Item: 16, Dungeon: 0xFF})
	if err != nil {
		t.Fatal(err)
	}
	digits := map[uint16]int{}
	for i, w := range got {
		if w&0x3FF >= 0x90 && w&0x3FF <= 0x99 {
			digits[uint16(i)] = int(w&0x3FF - 0x90)
		}
	}
	// the rupees' digits, 1 2 3 4 in a row:
	found := false
	for i := 0; i+3 < underworldmap.HUDWords; i++ {
		if d, ok := digits[uint16(i)]; ok && d == 1 {
			if digits[uint16(i+1)] == 2 && digits[uint16(i+2)] == 3 && digits[uint16(i+3)] == 4 {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("expected the rupees 1234 in the HUD; got %04X", got[:])
	}
	// the red potion's bottom right tile, which z3randomizer changes from $24E3 to $2413:
	if w := got[hudXY(6, 2)]; w != 0x2413 {
		t.Errorf("expected the red potion's tile $2413 at the item box's bottom right; got $%04X", w)
	}
}

// TestHUDFromROM_ItemCounter: a z3randomizer ROM with the item counter on (ItemCounterHUD, PC $180039) draws the items
// collected (TotalItemCounter, $7EF423), a slash and the seed's total (TotalItemCount, PC $180196, which its
// Init_PostRAMClear keeps as tiles in WRAM) where the vanilla HUD has "-LIFE-", outdoors too: there the game leaves the
// counter as it last drew it indoors. Skipped unless ALTTP_RANDO_ROM names a ROM with the counter on (the door
// randomizers' alttpr_av_*.sfc have it).
func TestHUDFromROM_ItemCounter(t *testing.T) {
	path := os.Getenv("ALTTP_RANDO_ROM")
	if path == "" {
		t.Skip("ALTTP_RANDO_ROM not set")
	}
	rom, err := os.ReadFile(path)
	if err != nil {
		t.Skip(err)
	}
	if len(rom) < 0x180198 || rom[0x180039] == 0 {
		t.Skip("the ROM's item counter is off")
	}
	total := int(rom[0x180196]) | int(rom[0x180197])<<8
	m, err := underworldmap.NewMenus(rom)
	if err != nil {
		t.Fatal(err)
	}
	s := hudTestSave(10, 0)
	s[0x423] = 57
	// the digits of n, without leading zeros:
	digits := func(n int) (w []uint16) {
		for _, c := range []byte(strconv.Itoa(n)) {
			w = append(w, 0x2490+uint16(c-'0'))
		}
		return
	}
	want := append(append(digits(57), 0x2830), digits(total)...)
	for _, indoors := range []bool{true, false} {
		got, err := m.HUD(underworldmap.HUDState{SRAM: s, Dungeon: 0xFF, Indoors: indoors})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for i := 0; i+len(want) <= hudCols; i++ {
			match := true
			for k, w := range want {
				if got[i+k] != w {
					match = false
					break
				}
			}
			found = found || match
		}
		if !found {
			t.Errorf("indoors %v: expected 57/%d (%04X) in the HUD's top row; got %04X", indoors, total, want, got[:hudCols])
		}
	}
}
