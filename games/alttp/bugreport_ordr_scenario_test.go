package alttp

import (
	"strings"
	"testing"
)

// A player's report of an Overworld + Door Randomizer seed from avianart.games (https://avianart.games/perm/0bxpcyNmN,
// built with Door Randomizer 1.5.10-u and Overworld Randomizer 0.8.0.4-u), two players on o2:
//
//	"Seed is set to all dungeons, so killing all 10 dungeon boss + both aghs, and couldn't pull ped, turn in mushroom,
//	use the shovel, or enter GT. I only killed 5 bosses and personally got the rewards. Other player killed the others
//	and ganon is still immune. Doing testing the dungeon prizes don't seem to be being rewarded properly. They visually
//	show in the menu, but going to the boss rooms causes them to drop anyway. Even collecting the rest doesn't make
//	ganon vulnerable. [...] Also swords and shields synced weirdly. An individual player had to collect the swords to
//	upgrade them, otherwise if the players collect unique swords they're all fighter swords."
//
// The ROM is titled "ORAVT_1_1_0bxpcyNmN", which o2 didn't recognize as a randomizer, so it synced it as the vanilla
// game: none of the randomizer's SRAM (item tracking, counters, dungeons completed) was synced, and the Y item slots
// were synced by their highest value. It is told by the "DR" its base patch puts at $A7:8000 and the version at
// $A7:8010 (see romDoorRandomizerVersion). Each test below is one of the report's issues, with the reporter's ROM.

const (
	brTitle = "ORAVT_1_1_0bxpcyNmN"

	brY1          = uint16(0xF38C) // InventoryTracking: the items the Y button swaps among
	brMushroom    = uint16(0xF344) // $01 = mushroom, $02 = magic powder
	brFlute       = uint16(0xF34C) // $01 = shovel, $02 = flute, $03 = active flute
	brProgress    = uint16(0xF3C5) // ProgressIndicator: $03 = Agahnim 1 defeated
	brAga2Room    = uint16(0xF01B) // the high byte of room $0D's flags (Agahnim 2's room); $08 = boss defeated
	brDungeonsHi  = uint16(0xF472) // DungeonsCompleted, a word of one bit per dungeon
	brDungeonsLo  = uint16(0xF473)
	brLocsChecked = uint16(0xF4B0) // DungeonLocationsChecked, a word per dungeon from the sewers on
)

// brPrepROM writes the marks the Door and Overworld Randomizers leave in the reporter's ROM:
func brPrepROM(rom []byte) {
	copy(rom[romDoorRandomizerMark:], "DR")
	copy(rom[romDoorRandomizerVersionAddr:], "1.5.10-u")
	copy(rom[0x150000:], "OR")
	copy(rom[0x150010:], "0.8.0.4-u")
}

func newBugReportScenario(t *testing.T) *skScenario {
	t.Helper()
	h := newSKScenarioROM(t, 2, brTitle, brPrepROM)
	h.onOverworld(0, 0)
	h.onOverworld(1, 0)
	h.frames(pgSettleFrames)
	return h
}

// The reporter's seed asks for these in its GoalConditionTable ($B0:8198), which the game checks with
// CheckConditionPass (goalitem.asm):
//
//	GanonsTowerOpen: 02 07 FF     CrystalCounter >= 7
//	GanonVulnerable: 81 82 06 07  PendantCounter >= 3, CrystalCounter >= 7, ProgressIndicator >= 3 (Agahnim 1),
//	                 FF           room $0D's boss defeated flag (Agahnim 2)
//	PedPull:         81 FF        PendantCounter >= 3

func (h *skScenario) brPedPulls(i int) bool {
	return h.gs[i].e.WRAM[pgPendantCount] >= 3
}

func (h *skScenario) brTowerOpens(i int) bool {
	return h.gs[i].e.WRAM[pgCrystalCount] >= 7
}

func (h *skScenario) brGanonVulnerable(i int) bool {
	w := h.gs[i].e.WRAM
	return w[pgPendantCount] >= 3 && w[pgCrystalCount] >= 7 && w[brProgress] >= 3 && w[brAga2Room]&0x08 != 0
}

func TestBugReportORDR_RecognizedAsDoorRandomizer(t *testing.T) {
	h := newSKScenarioROM(t, 1, brTitle, brPrepROM)
	g := h.gs[0].g
	if !g.isVTRandomizer() {
		t.Errorf("%q: expected a randomizer ROM", brTitle)
	}
	if !g.isDoorRandomizer() {
		t.Errorf("%q: expected a Door Randomizer ROM with DungeonLocationsChecked in words", brTitle)
	}
}

// "couldn't pull ped": each player got some of the pendants; the game counts only those it gave in PendantCounter.
func TestBugReportORDR_PedestalPullsWithPendantsFromBothPlayers(t *testing.T) {
	h := newBugReportScenario(t)
	h.gs[0].e.WRAM[pgPendants], h.gs[0].e.WRAM[pgPendantCount] = 0x05, 2
	h.gs[1].e.WRAM[pgPendants], h.gs[1].e.WRAM[pgPendantCount] = 0x02, 1
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after the pendants", pgPendants, 0x07)
	for i := range h.gs {
		if !h.brPedPulls(i) {
			t.Errorf("g%d: expected the pedestal to pull with all three pendants; PendantCounter = %d", i+1, h.gs[i].e.WRAM[pgPendantCount])
		}
	}
}

// "couldn't ... enter GT": GT opens on CrystalCounter, which counts only the crystals the local game gave.
func TestBugReportORDR_GanonsTowerOpensWithCrystalsFromBothPlayers(t *testing.T) {
	h := newBugReportScenario(t)
	// crystals are bits $02 (1), $10 (2), $40 (3), $20 (4), $04 (5), $01 (6), $08 (7):
	h.gs[0].e.WRAM[pgCrystals], h.gs[0].e.WRAM[pgCrystalCount] = 0x52, 3
	h.gs[1].e.WRAM[pgCrystals], h.gs[1].e.WRAM[pgCrystalCount] = 0x2D, 4
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after the crystals", pgCrystals, 0x7F)
	for i := range h.gs {
		if !h.brTowerOpens(i) {
			t.Errorf("g%d: expected GT to open with all seven crystals; CrystalCounter = %d", i+1, h.gs[i].e.WRAM[pgCrystalCount])
		}
	}
}

// "killing all 10 dungeon boss + both aghs ... ganon is still immune": one player killed five bosses and Agahnim 1,
// the other the other five and Agahnim 2.
func TestBugReportORDR_GanonVulnerableWithBossesFromBothPlayers(t *testing.T) {
	h := newBugReportScenario(t)
	g1, g2 := h.gs[0].e, h.gs[1].e
	g1.WRAM[pgPendants], g1.WRAM[pgPendantCount] = 0x07, 3
	g1.WRAM[pgCrystals], g1.WRAM[pgCrystalCount] = 0x12, 2
	g1.WRAM[brProgress] = 3
	g2.WRAM[pgCrystals], g2.WRAM[pgCrystalCount] = 0x6D, 5
	g2.WRAM[brProgress] = 2
	g2.WRAM[brAga2Room] |= 0x08
	h.frames(pgSettleFrames)
	for i := range h.gs {
		if !h.brGanonVulnerable(i) {
			w := h.gs[i].e.WRAM
			t.Errorf("g%d: expected Ganon vulnerable; PendantCounter = %d, CrystalCounter = %d, ProgressIndicator = %d, room $0D flags = $%02x__",
				i+1, w[pgPendantCount], w[pgCrystalCount], w[brProgress], w[brAga2Room])
		}
	}
}

// "Even collecting the rest doesn't make ganon vulnerable": a crystal picked up again (the boss prize rescue drops a
// prize another player got) counts again; the counter stays the number of crystals.
func TestBugReportORDR_CrystalPickedUpAgainCountsOnce(t *testing.T) {
	h := newBugReportScenario(t)
	h.gs[0].e.WRAM[pgCrystals], h.gs[0].e.WRAM[pgCrystalCount] = 0x7F, 7
	h.frames(pgSettleFrames)
	h.gs[1].e.WRAM[pgCrystalCount]++
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after a crystal picked up again", pgCrystalCount, 7)
}

// "They visually show in the menu, but going to the boss rooms causes them to drop anyway": the boss drops its prize
// unless the dungeon's bit is in DungeonsCompleted.
func TestBugReportORDR_DungeonsCompletedByEitherPlayer(t *testing.T) {
	h := newBugReportScenario(t)
	h.gs[0].e.WRAM[brDungeonsHi], h.gs[0].e.WRAM[brDungeonsLo] = 0x24, 0x80
	h.gs[1].e.WRAM[brDungeonsHi], h.gs[1].e.WRAM[brDungeonsLo] = 0x42, 0x08
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after the dungeons completed", brDungeonsHi, 0x66)
	h.expectAllWRAM("after the dungeons completed", brDungeonsLo, 0x88)
}

// "couldn't ... turn in mushroom": the other player got the magic powder, which replaced the mushroom by its higher
// value in the mushroom slot.
func TestBugReportORDR_MushroomKeptWhenTheOtherPlayerGetsThePowder(t *testing.T) {
	h := newBugReportScenario(t)
	h.gs[0].e.WRAM[brMushroom], h.gs[0].e.WRAM[brY1] = 1, IS1Mushroom
	h.gs[1].e.WRAM[brMushroom], h.gs[1].e.WRAM[brY1] = 2, IS1MagicPowder
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after the mushroom and powder", brY1, IS1Mushroom|IS1MagicPowder)
	if v := h.gs[0].e.WRAM[brMushroom]; v != 1 {
		t.Errorf("g1: expected the mushroom to stay in its slot, to turn in; got $%02x", v)
	}
}

// "couldn't ... use the shovel": the other player got the flute, which replaced the shovel in their slot.
func TestBugReportORDR_ShovelKeptWhenTheOtherPlayerGetsTheFlute(t *testing.T) {
	h := newBugReportScenario(t)
	h.gs[0].e.WRAM[brFlute], h.gs[0].e.WRAM[brY1] = 1, IS1Shovel
	h.gs[1].e.WRAM[brFlute], h.gs[1].e.WRAM[brY1] = 2, IS1FluteInactive
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after the shovel and flute", brY1, IS1Shovel|IS1FluteInactive)
	if v := h.gs[0].e.WRAM[brFlute]; v != 1 {
		t.Errorf("g1: expected the shovel to stay in its slot; got $%02x", v)
	}
}

// "if the players collect unique swords they're all fighter swords":
func TestBugReportORDR_SwordsAndShieldsFromBothPlayersAddUp(t *testing.T) {
	h := newBugReportScenario(t)
	h.getProgressiveSword(0)
	h.frames(pgSettleFrames)
	h.getProgressiveSword(1)
	h.getProgressiveShield(0)
	h.frames(pgSettleFrames)
	h.getProgressiveShield(1)
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after two swords", pgSword, 2)
	h.expectAllWRAM("after two swords", pgHighestSword, 2)
	h.expectAllWRAM("after two shields", pgShield, 2)
	h.expectAllWRAM("after two shields", pgHighestShield, 2)
}

// The Door Randomizer counts the locations checked in each dungeon in words at $7EF4B0 (the HUD shows them), which add
// up when two players check different locations:
func TestBugReportORDR_DungeonLocationsChecked(t *testing.T) {
	h := newBugReportScenario(t)
	// Eastern Palace is the third word:
	h.gs[0].e.WRAM[brLocsChecked+4] = 3
	h.gs[1].e.WRAM[brLocsChecked+4] = 5
	h.frames(pgSettleFrames)
	h.expectAllWRAM("after checking locations", brLocsChecked+4, 8)
	h.expectAllWRAM("after checking locations", brLocsChecked+5, 0)
	// the neighboring words are untouched:
	h.expectAllWRAM("after checking locations", brLocsChecked+2, 0)
	h.expectAllWRAM("after checking locations", brLocsChecked+6, 0)
}

// The top counter, TotalItemCounter ($7EF423), was 24/920 for one player and 0/920 for the other in an ORAVT seed:
func TestBugReportORDR_TotalItemCounter(t *testing.T) {
	h := newSKScenarioROM(t, 2, brTitle, brPrepROM)
	h.onOverworld(0, 0)
	h.setItemCounter(0, 24)
	h.onOverworld(1, 0)
	h.frames(pgSettleFrames)
	h.expectItemCounters("after catching up", 24)

	h.checkLocations(0, 2)
	h.checkLocations(1, 3)
	h.frames(pgSettleFrames)
	h.expectItemCounters("after checking locations", 29)
}

func TestDescribeROM(t *testing.T) {
	for _, tc := range []struct {
		title       string
		prep        func(rom []byte)
		description string
		warns       bool
	}{
		{brTitle, brPrepROM, "Door Randomizer 1.5.10-u (Overworld Randomizer 0.8.0.4-u)", false},
		{"DR151_1_1_288795599", func(rom []byte) {
			copy(rom[romDoorRandomizerMark:], "DR")
			copy(rom[romDoorRandomizerVersionAddr:], "1.5.1")
		}, "Door Randomizer 1.5.1", false},
		{"ER101_1_1_288795599", func(rom []byte) { copy(rom[romDoorRandomizerMark:], "DR") }, "Door Randomizer before 1.3", false},
		{"VT ry08z8Q5y5", nil, "ALTTPR (VT randomizer)", false},
		{"AP250_1_1_16070690178", nil, "AP randomizer", false},
		{"ZELDANODENSETSU      ", nil, "the vanilla Japanese game", false},
		{"LOZ: PARALLEL WORLDS ", nil, "the vanilla game", true},
		{"XYZRANDO_1_1_12345678", nil, "the vanilla game", true},
	} {
		system, rom, err := createTestEmulatorPrep(tc.title, nil, tc.prep)
		if err != nil {
			t.Fatal(err)
		}
		_ = system
		if d, _ := describeROM(rom); d != tc.description {
			t.Errorf("%q: expected description %q; got %q", tc.title, tc.description, d)
		}
		w := unrecognizedROMWarning(rom)
		if (w != "") != tc.warns {
			t.Errorf("%q: expected a warning %v; got %q", tc.title, tc.warns, w)
		}
		if tc.warns && !strings.Contains(w, "may not sync correctly") {
			t.Errorf("%q: unexpected warning %q", tc.title, w)
		}
	}
}
