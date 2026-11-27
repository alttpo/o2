package alttp

import (
	"encoding/binary"
	"testing"
)

const (
	csRupees      = uint16(0xF360)
	csBombs       = uint16(0xF343)
	csArrows      = uint16(0xF377)
	csBow         = uint16(0xF340)
	csBombsCap    = uint16(0xF370)
	csArrowsCap   = uint16(0xF371)
	csSpriteState = uint16(0x0DD0)
	csSpriteType  = uint16(0x0E20)
	csSettle      = 16
)

// newConsumablesScenario makes players on the overworld with the given consumable syncs on and the same counts.
func newConsumablesScenario(t *testing.T, players int, rupees uint16, bombs, arrows uint8) *skScenario {
	t.Helper()
	h := newSKScenario(t, players)
	for i, gs := range h.gs {
		gs.g.SyncRupees, gs.g.SyncBombs, gs.g.SyncArrows = true, true, true
		h.onOverworld(i, 0)
		h.setConsumables(i, rupees, bombs, arrows)
		// randomizer capacities (the test ROM is a VT randomizer):
		gs.e.WRAM[csBombsCap] = 10
		gs.e.WRAM[csArrowsCap] = 30
		gs.e.WRAM[csBow] = 2
	}
	h.frames(csSettle)
	return h
}

func (h *skScenario) setConsumables(i int, rupees uint16, bombs, arrows uint8) {
	e := h.gs[i].e
	binary.LittleEndian.PutUint16(e.WRAM[csRupees:], rupees)
	e.WRAM[csBombs] = bombs
	e.WRAM[csArrows] = arrows
}

func (h *skScenario) rupees(i int) uint16 {
	return binary.LittleEndian.Uint16(h.gs[i].e.WRAM[csRupees:])
}

func (h *skScenario) addRupees(i int, d int) {
	binary.LittleEndian.PutUint16(h.gs[i].e.WRAM[csRupees:], uint16(int(h.rupees(i))+d))
}

func (h *skScenario) expectConsumables(when string, rupees uint16, bombs, arrows uint8) {
	h.t.Helper()
	for i, gs := range h.gs {
		e := gs.e
		if r := h.rupees(i); r != rupees || e.WRAM[csBombs] != bombs || e.WRAM[csArrows] != arrows {
			h.t.Errorf(
				"%s: g%d: expected %d rupees, %d bombs, %d arrows; got %d, %d, %d",
				when, i+1, rupees, bombs, arrows, r, e.WRAM[csBombs], e.WRAM[csArrows],
			)
		}
	}
}

func TestConsumablesScenario_RupeePickupSyncs(t *testing.T) {
	h := newConsumablesScenario(t, 3, 100, 5, 10)
	h.expectConsumables("initial", 100, 5, 10)

	h.addRupees(0, 1)
	h.frames(csSettle)
	h.expectConsumables("after g1 picks up a rupee", 101, 5, 10)

	h.addRupees(2, -50)
	h.frames(csSettle)
	h.expectConsumables("after g3 spends 50 rupees", 51, 5, 10)
}

func TestConsumablesScenario_ConcurrentChangesAllCount(t *testing.T) {
	h := newConsumablesScenario(t, 2, 100, 5, 10)

	// in the same frame: g1 picks up 5 rupees, uses a bomb and fires an arrow; g2 spends 20 rupees, uses 2 bombs and
	// picks up 5 arrows:
	h.addRupees(0, 5)
	h.gs[0].e.WRAM[csBombs]--
	h.gs[0].e.WRAM[csArrows]--
	h.addRupees(1, -20)
	h.gs[1].e.WRAM[csBombs] -= 2
	h.gs[1].e.WRAM[csArrows] += 5
	h.frames(csSettle)
	h.expectConsumables("after concurrent changes", 85, 2, 14)
}

func TestConsumablesScenario_CappedAtCapacityAndZero(t *testing.T) {
	h := newConsumablesScenario(t, 2, 990, 9, 1)

	// g1 has more capacity than g2:
	h.gs[0].e.WRAM[csBombsCap] = 15
	h.frames(csSettle)

	h.addRupees(0, 20)
	h.gs[0].e.WRAM[csBombs] += 4
	h.frames(csSettle)
	if r := h.rupees(1); r != 999 {
		t.Errorf("g2: expected rupees capped at 999; got %d", r)
	}
	if b := h.gs[1].e.WRAM[csBombs]; b != 10 {
		t.Errorf("g2: expected bombs capped at 10; got %d", b)
	}

	// g2 fires its last arrow while g1 fires its own:
	h.gs[0].e.WRAM[csArrows] = 0
	h.gs[1].e.WRAM[csArrows] = 0
	h.frames(csSettle)
	for i := range h.gs {
		if a := h.gs[i].e.WRAM[csArrows]; a != 0 {
			t.Errorf("g%d: expected arrows capped at 0; got %d", i+1, a)
		}
	}
}

func TestConsumablesScenario_EachToggleIsSeparate(t *testing.T) {
	h := newConsumablesScenario(t, 2, 100, 5, 10)
	h.gs[1].g.SyncRupees = false
	h.gs[1].g.SyncArrows = false
	h.frames(csSettle)

	h.addRupees(0, 10)
	h.gs[0].e.WRAM[csBombs]++
	h.gs[0].e.WRAM[csArrows]++
	h.frames(csSettle)
	if r := h.rupees(1); r != 100 {
		t.Errorf("g2: rupee sync is off; expected 100 rupees, got %d", r)
	}
	if b := h.gs[1].e.WRAM[csBombs]; b != 6 {
		t.Errorf("g2: bomb sync is on; expected 6 bombs, got %d", b)
	}
	if a := h.gs[1].e.WRAM[csArrows]; a != 10 {
		t.Errorf("g2: arrow sync is off; expected 10 arrows, got %d", a)
	}

	// g2's changes while its rupee sync is off don't reach g1:
	h.addRupees(1, -30)
	h.frames(csSettle)
	if r := h.rupees(0); r != 110 {
		t.Errorf("g1: expected g2's rupees not to be synced; got %d", r)
	}

	// turning it on catches g2 up to the group:
	h.gs[1].g.SyncRupees = true
	h.frames(csSettle)
	if r := h.rupees(1); r != 110 {
		t.Errorf("g2: expected to catch up to 110 rupees once rupee sync is on; got %d", r)
	}
	h.addRupees(1, 5)
	h.frames(csSettle)
	if r := h.rupees(0); r != 115 {
		t.Errorf("g1: expected g2's rupees to sync once on; got %d", r)
	}
}

func TestConsumablesScenario_ArcheryGameHoldsArrows(t *testing.T) {
	h := newConsumablesScenario(t, 2, 100, 5, 10)

	// g2 is in the archery game, which sets its arrows back every frame:
	e := h.gs[1].e
	e.WRAM[csSpriteState+2] = 0x09
	e.WRAM[csSpriteType+2] = 0x65
	h.frames(csSettle)

	h.gs[0].e.WRAM[csArrows] += 5
	h.frames(csSettle)
	if a := e.WRAM[csArrows]; a != 10 {
		t.Errorf("g2: expected arrows untouched in the archery game; got %d", a)
	}

	// once g2 leaves, it gets the arrows:
	e.WRAM[csSpriteState+2] = 0
	h.frames(csSettle)
	h.expectConsumables("after leaving the archery game", 100, 5, 15)
}

func TestConsumablesScenario_BowGetsArrows(t *testing.T) {
	h := newConsumablesScenario(t, 2, 100, 5, 0)
	for _, gs := range h.gs {
		gs.e.WRAM[csBow] = 1
	}
	h.frames(csSettle)

	h.gs[0].e.WRAM[csArrows] = 10
	h.gs[0].e.WRAM[csBow] = 2
	h.frames(csSettle)
	if b := h.gs[1].e.WRAM[csBow]; b != 2 {
		t.Errorf("g2: expected the bow with arrows (2); got %d", b)
	}

	h.gs[0].e.WRAM[csArrows] = 0
	h.gs[0].e.WRAM[csBow] = 1
	h.frames(csSettle)
	if b := h.gs[1].e.WRAM[csBow]; b != 1 {
		t.Errorf("g2: expected the bow without arrows (1); got %d", b)
	}
}

func TestConsumablesScenario_ReloadAdoptsLatest(t *testing.T) {
	h := newConsumablesScenario(t, 2, 100, 5, 10)
	h.addRupees(0, 25)
	h.frames(csSettle)

	// g2 save & quits to the file select screen and loads a save file with other counts:
	h.gs[1].e.WRAM[skModule] = 0x01
	h.frames(4)
	h.onOverworld(1, 0)
	h.setConsumables(1, 3, 1, 2)
	h.frames(csSettle)
	if r := h.rupees(1); r != 125 {
		t.Errorf("g2: expected to adopt g1's 125 rupees after reloading; got %d", r)
	}
	if r := h.rupees(0); r != 125 {
		t.Errorf("g1: expected g2's reload not to change its rupees; got %d", r)
	}
}
