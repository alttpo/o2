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

func TestItemCounterScenario_LocationsCheckedByDifferentPlayersAddUp(t *testing.T) {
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

func TestItemCounterScenario_PlayerWithoutHistoryCatchesUp(t *testing.T) {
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

func TestItemCounterScenario_NotInVanilla(t *testing.T) {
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
