package alttp

import (
	"strings"
	"testing"
)

const (
	pgHighestSword  = uint16(0xF417)
	pgSword         = uint16(0xF359)
	pgHighestShield = uint16(0xF422)
	pgShield        = uint16(0xF35A)
	pgGloves        = uint16(0xF354)
	pgPendants      = uint16(0xF374)
	pgCrystals      = uint16(0xF37A)
	pgPendantCount  = uint16(0xF429)
	pgCrystalCount  = uint16(0xF476)
	pgNpcFlags      = uint16(0xF410)
	// SRAM items go out every 16 frames:
	pgSettleFrames = 40
)

// getProgressiveSword does what the game does when Link gets a progressive sword: ResolveLootID gives the sword after
// HighestSword, and the receipt sets SwordEquipment and HighestSword to it.
func (h *skScenario) getProgressiveSword(i int) {
	e := h.gs[i].e
	next := e.WRAM[pgHighestSword] + 1
	e.WRAM[pgSword] = next
	e.WRAM[pgHighestSword] = next
}

func (h *skScenario) getProgressiveShield(i int) {
	e := h.gs[i].e
	next := e.WRAM[pgHighestShield] + 1
	e.WRAM[pgShield] = next
	e.WRAM[pgHighestShield] = next
}

func (h *skScenario) expectAllWRAM(when string, offs uint16, want uint8) {
	h.t.Helper()
	for i, gs := range h.gs {
		if got := gs.e.WRAM[offs]; got != want {
			h.t.Errorf("%s: g%d: expected WRAM[$%04x] = $%02x; got $%02x", when, i+1, offs, want, got)
		}
	}
}

func (h *skScenario) expectNotification(when string, i int, substr string) {
	h.t.Helper()
	for _, n := range h.n[i] {
		if strings.Contains(n, substr) {
			return
		}
	}
	h.t.Errorf("%s: g%d: expected a notification containing %q; got %q", when, i+1, substr, h.n[i])
}

func TestProgressiveScenario_SwordsFoundByDifferentPlayersAddUp(t *testing.T) {
	h := newSKScenario(t, 2)
	h.onOverworld(0, 0)
	h.onOverworld(1, 0)
	h.frames(pgSettleFrames)

	// each player finds a progressive sword in the same frame; both were fighter swords before:
	h.getProgressiveSword(0)
	h.getProgressiveSword(1)
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after two progressive swords", pgHighestSword, 2)
	h.expectAllWRAM("after two progressive swords", pgSword, 2)
	h.expectNotification("after two progressive swords", 0, "got Master Sword from g2")
	h.expectNotification("after two progressive swords", 1, "got Master Sword from g1")

	// and later one more, by one player:
	h.getProgressiveSword(1)
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after a third progressive sword", pgHighestSword, 3)
	h.expectAllWRAM("after a third progressive sword", pgSword, 3)

	// two more go no further than the golden sword:
	h.getProgressiveSword(0)
	h.getProgressiveSword(1)
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after five progressive swords", pgHighestSword, 4)
	h.expectAllWRAM("after five progressive swords", pgSword, 4)
}

func TestProgressiveScenario_ShieldsAndGloves(t *testing.T) {
	h := newSKScenario(t, 3)
	for i := 0; i < 3; i++ {
		h.onOverworld(i, 0)
	}
	h.frames(pgSettleFrames)

	h.getProgressiveShield(0)
	h.getProgressiveShield(2)
	h.gs[1].e.WRAM[pgGloves] = 1
	h.gs[2].e.WRAM[pgGloves] = 1
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after two shields and two gloves", pgHighestShield, 2)
	h.expectAllWRAM("after two shields and two gloves", pgShield, 2)
	h.expectAllWRAM("after two shields and two gloves", pgGloves, 2)
}

func TestProgressiveScenario_NewPlayerCatchesUp(t *testing.T) {
	h := newSKScenario(t, 2)
	h.onOverworld(0, 0)
	h.gs[0].e.WRAM[pgSword] = 3
	h.gs[0].e.WRAM[pgHighestSword] = 3
	// g2 is a fresh game; it adopts g1's sword level once rather than adding g1's levels on top of its own:
	h.onOverworld(1, 0)
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after catching up", pgHighestSword, 3)
	h.expectAllWRAM("after catching up", pgSword, 3)

	// a sword found afterwards is added:
	h.getProgressiveSword(1)
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after a progressive sword", pgHighestSword, 4)
}

func TestPrizeCountersScenario_CountersFollowTheSyncedBits(t *testing.T) {
	h := newSKScenario(t, 2)
	h.onOverworld(0, 0)
	h.onOverworld(1, 0)
	// g1 got the red pendant and crystal 1, g2 the blue pendant and crystals 2 and 3:
	h.gs[0].e.WRAM[pgPendants], h.gs[0].e.WRAM[pgPendantCount] = 0x01, 1
	h.gs[0].e.WRAM[pgCrystals], h.gs[0].e.WRAM[pgCrystalCount] = 0x02, 1
	h.gs[1].e.WRAM[pgPendants], h.gs[1].e.WRAM[pgPendantCount] = 0x02, 1
	h.gs[1].e.WRAM[pgCrystals], h.gs[1].e.WRAM[pgCrystalCount] = 0x50, 2
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after syncing prizes", pgPendants, 0x03)
	h.expectAllWRAM("after syncing prizes", pgPendantCount, 2)
	h.expectAllWRAM("after syncing prizes", pgCrystals, 0x52)
	h.expectAllWRAM("after syncing prizes", pgCrystalCount, 3)

	// g1 picks up crystal 2 again, which the game counts again:
	h.gs[0].e.WRAM[pgCrystalCount]++
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after a crystal counted twice", pgCrystalCount, 3)
}

func TestPrizeCountersScenario_NotWhileHoldingUpAnItem(t *testing.T) {
	h := newSKScenario(t, 1)
	h.onOverworld(0, 0)
	e := h.gs[0].e
	e.WRAM[pgCrystals], e.WRAM[pgCrystalCount] = 0x02, 1
	h.frames(pgSettleFrames)

	// the bit is set, the counter not yet, while Link holds up the crystal:
	e.WRAM[hpFrozen] = 1
	e.WRAM[pgCrystals] |= 0x10
	h.frames(pgSettleFrames)
	if v := e.WRAM[pgCrystalCount]; v != 1 {
		t.Errorf("expected the crystal counter left alone while holding up an item; got %d", v)
	}
	e.WRAM[pgCrystalCount]++
	e.WRAM[hpFrozen] = 0
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after the crystal", pgCrystalCount, 2)
}

func TestNpcFlagsScenario_SyncedAsBits(t *testing.T) {
	h := newSKScenario(t, 2)
	h.onOverworld(0, 0)
	h.onOverworld(1, 0)
	// g1 got the item from the old man ($01) and the library ($80), g2 from King Zora ($02):
	h.gs[0].e.WRAM[pgNpcFlags] = 0x81
	h.gs[1].e.WRAM[pgNpcFlags] = 0x02
	// g1 got the mushroom in the Lost Woods ($10), g2 the Ether tablet ($01):
	h.gs[0].e.WRAM[pgNpcFlags+1] = 0x10
	h.gs[1].e.WRAM[pgNpcFlags+1] = 0x01
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after syncing NPC flags", pgNpcFlags, 0x83)
	h.expectAllWRAM("after syncing NPC flags", pgNpcFlags+1, 0x11)
}

func TestDoorRandomizerDetection(t *testing.T) {
	for _, tc := range []struct {
		title string
		doors bool
	}{
		{"DR151_1_1_288795599", true},
		{"DR130_1_1_288795599", true},
		{"DR129_1_1_288795599", false},
		{"ER101_1_1_288795599", false},
		{"VT test", false},
	} {
		if got := isDoorRandomizerTitle([]byte(tc.title)); got != tc.doors {
			t.Errorf("%q: expected door randomizer %v; got %v", tc.title, tc.doors, got)
		}
	}
	if base, stride := dungeonLocationsChecked(true); base != 0x4B0 || stride != 2 {
		t.Errorf("door randomizer: expected locations checked at $4B0 by words; got $%03x by %d", base, stride)
	}
	if base, stride := dungeonLocationsChecked(false); base != 0x4C0 || stride != 1 {
		t.Errorf("ALTTPR: expected locations checked at $4C0 by bytes; got $%03x by %d", base, stride)
	}
}
