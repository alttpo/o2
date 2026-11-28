package alttp

import "testing"

const (
	icCounter = uint16(0xF423)
	icHUDFlag = uint16(0xBE00)
)

func (h *skScenario) itemCounter(i int) uint16 {
	e := h.gs[i].e
	return uint16(e.WRAM[icCounter]) | uint16(e.WRAM[icCounter+1])<<8
}

func (h *skScenario) setItemCounter(i int, v uint16) {
	e := h.gs[i].e
	e.WRAM[icCounter] = uint8(v)
	e.WRAM[icCounter+1] = uint8(v >> 8)
}

// checkLocations does what AddInventory does for n items received from locations.
func (h *skScenario) checkLocations(i int, n uint16) {
	h.setItemCounter(i, h.itemCounter(i)+n)
}

func (h *skScenario) expectItemCounters(when string, want uint16) {
	h.t.Helper()
	for i := range h.gs {
		if got := h.itemCounter(i); got != want {
			h.t.Errorf("%s: g%d: expected TotalItemCounter = %d; got %d", when, i+1, want, got)
		}
	}
}

func TestLocationCountersScenario_LocationsCheckedByDifferentPlayersAddUp(t *testing.T) {
	h := newSKScenario(t, 2)
	h.onOverworld(0, 0)
	h.onOverworld(1, 0)
	h.frames(pgSettleFrames)

	// each player checks different locations, some in the same frame:
	h.checkLocations(0, 1)
	h.checkLocations(1, 1)
	h.frames(pgSettleFrames)
	h.expectItemCounters("after a location each", 2)
	for i := range h.gs {
		if h.gs[i].e.WRAM[icHUDFlag] == 0 {
			t.Errorf("g%d: expected UpdateHUDFlag set to redraw the counter", i+1)
		}
	}

	for n := 0; n < 11; n++ {
		h.checkLocations(n&1, 1)
		h.frame()
	}
	h.checkLocations(1, 300)
	h.frames(pgSettleFrames)
	h.expectItemCounters("after more locations", 313)
}

func TestLocationCountersScenario_PlayerWithoutHistoryCatchesUp(t *testing.T) {
	h := newSKScenario(t, 2)
	// the bug report: one player had 24/920, the other 0/920:
	h.onOverworld(0, 0)
	h.setItemCounter(0, 24)
	h.onOverworld(1, 0)
	h.frames(pgSettleFrames)
	h.expectItemCounters("after catching up", 24)

	// a location checked afterwards is added once:
	h.checkLocations(1, 1)
	h.frames(pgSettleFrames)
	h.expectItemCounters("after a location", 25)
	h.checkLocations(0, 1)
	h.frames(pgSettleFrames)
	h.expectItemCounters("after another location", 26)
}

func TestLocationCountersScenario_NotInVanilla(t *testing.T) {
	h := newSKScenarioROM(t, 2, "ZELDANODENSETSU", nil)
	h.onOverworld(0, 0)
	h.onOverworld(1, 0)
	h.frames(pgSettleFrames)
	h.checkLocations(0, 3)
	h.frames(pgSettleFrames)
	if got := h.itemCounter(1); got != 0 {
		t.Errorf("vanilla: expected $7EF423 untouched; got %d", got)
	}
}

// ALTTPR counts the locations checked in each dungeon in bytes at $7EF4C0:
func TestLocationCountersScenario_DungeonsAddUp(t *testing.T) {
	h := newSKScenario(t, 2)
	h.onOverworld(0, 0)
	h.onOverworld(1, 0)
	h.frames(pgSettleFrames)

	for d := uint16(0); d < 0xE; d++ {
		h.gs[0].e.WRAM[0xF4C0+d] = uint8(d)
		h.gs[1].e.WRAM[0xF4C0+d] = 1
	}
	h.frames(pgSettleFrames * 3)
	for d := uint16(0); d < 0xE; d++ {
		h.expectAllWRAM(dungeonNames[d], 0xF4C0+d, uint8(d)+1)
	}
	h.expectAllWRAM("past the dungeons", 0xF4CE, 0)
	h.expectItemCounters("dungeons only", 0)

	// capped at 255:
	h.gs[0].e.WRAM[0xF4C2] = 250
	h.gs[1].e.WRAM[0xF4C2] = 10
	h.frames(pgSettleFrames)
	h.expectAllWRAM("capped", 0xF4C2, 255)
}

// Two players who each find a triforce piece both have two (GoalCounter, a word at $7EF418):
func TestLocationCountersScenario_TriforcePiecesAddUp(t *testing.T) {
	h := newSKScenario(t, 2)
	h.onOverworld(0, 0)
	h.onOverworld(1, 0)
	h.frames(pgSettleFrames)

	h.gs[0].e.WRAM[0xF418] = 1
	h.gs[1].e.WRAM[0xF418] = 1
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after a piece each", 0xF418, 2)
	h.expectAllWRAM("after a piece each", 0xF419, 0)

	h.gs[1].e.WRAM[0xF418] = 4
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after two more", 0xF418, 4)
}

// The keys found in each dungeon's chests (DungeonCollectedKeys, bytes at $7EF4E0) add up; the Door Randomizer's keys
// of all kinds (DungeonAllCollectedKeys, bytes at $7EF4F1 from Hyrule Castle on) too:
func TestLocationCountersScenario_KeysAddUp(t *testing.T) {
	h := newBugReportScenario(t)
	for d := uint16(0); d < 0xE; d++ {
		h.gs[0].e.WRAM[0xF4E0+d] = 1
		h.gs[1].e.WRAM[0xF4E0+d] = uint8(d)
	}
	for d := uint16(0); d < 0xD; d++ {
		h.gs[0].e.WRAM[0xF4F1+d] = uint8(d)
		h.gs[1].e.WRAM[0xF4F1+d] = 2
	}
	h.frames(pgSettleFrames * 4)
	for d := uint16(0); d < 0xE; d++ {
		h.expectAllWRAM(dungeonNames[d]+" chest keys", 0xF4E0+d, uint8(d)+1)
	}
	for d := uint16(0); d < 0xD; d++ {
		h.expectAllWRAM(dungeonNames[d+1]+" keys", 0xF4F1+d, uint8(d)+2)
	}
	// FileMarker, between the two tables, is left alone:
	h.expectAllWRAM("FileMarker", 0xF4F0, 0)
}

// ALTTPR has no DungeonAllCollectedKeys:
func TestLocationCountersScenario_NoAllKeysInALTTPR(t *testing.T) {
	h := newSKScenario(t, 2)
	h.onOverworld(0, 0)
	h.onOverworld(1, 0)
	h.frames(pgSettleFrames)
	h.gs[0].e.WRAM[0xF4F1] = 3
	h.frames(pgSettleFrames)
	if got := h.gs[1].e.WRAM[0xF4F1]; got != 0 {
		t.Errorf("expected $7EF4F1 untouched in ALTTPR; got %d", got)
	}
}
