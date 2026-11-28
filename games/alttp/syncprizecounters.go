package alttp

import (
	"fmt"
	"math/bits"

	"github.com/alttpo/snes/asm"
	"o2/games"
	"o2/snes"
)

// Pendant and crystal counters (VT randomizers)
//
// Besides the pendant ($7EF374) and crystal ($7EF37A) bits, z3randomizer counts them in PendantCounter ($7EF429) and
// CrystalCounter ($7EF476), which is what opens Ganon's Tower (GanonsTowerOpenMode 1 compares CrystalCounter with the
// number of crystals the seed asks for), what makes Ganon vulnerable in the crystals goals (CheckEnoughCrystalsForGanon)
// and what pulls the pedestal when the seed sets PedCheckMode 1. The game adds one to a counter when it gives a pendant
// or crystal, so the counters used to be synced by their highest value: two players who each got different crystals
// both kept the larger of their own counts rather than the number of crystals they have once the bits are synced.
//
// The counters are not synced. Each is kept at the number of bits set in its field, which is synced (as are the
// dungeons completed bits, $7EF472, that keep a dungeon's boss from dropping its prize again). That also undoes a
// count the game adds for a dungeon crystal picked up again: Ancilla_ReceiveItem's dungeon_crystal adds one for every
// crystal, owned or not, and the boss prize rescue (syncbossprize.go) drops a prize another player already got.
//
// The count is only written while the local player is in submodule 0 and not holding up an item: the game sets the bit
// and adds to the counter at different times of the item receipt.

// syncPrizeCounter returns the update generator keeping the counter at the number of bits of mask set in the SRAM
// field at fieldOffs.
func (g *Game) syncPrizeCounter(fieldOffs uint16, mask uint8) games.SyncableCustomU8Update {
	return func(s *games.SyncableCustomU8, newEmitter func() *asm.Emitter, index uint32) (isUpdated bool, a *asm.Emitter) {
		local := g.local
		if !(local.Module == 0x07 || local.Module == 0x09) || local.SubModule != 0 {
			return
		}
		if !g.wramFresh[0x02E4] || g.wram[0x02E4] != 0 {
			// Link is holding up an item; the game may be about to add to the counter:
			return
		}

		sram := g.LocalSyncablePlayer().ReadableMemory(games.SRAM)
		if !sram.IsFresh(s.Offset) || !sram.IsFresh(uint32(fieldOffs)) {
			return
		}

		field := sram.ReadU8(uint32(fieldOffs))
		counter := sram.ReadU8(s.Offset)
		want := uint8(bits.OnesCount8(field & mask))
		if counter == want {
			return
		}

		fieldAddr := sram.BusAddress(uint32(fieldOffs))
		counterAddr := sram.BusAddress(s.Offset)
		fail := fmt.Sprintf("fail%06x", counterAddr)
		next := fmt.Sprintf("next%06x", counterAddr)

		isUpdated, a = true, newEmitter()
		a.Comment(fmt.Sprintf("u8 [$%06x] = %d, the number of bits set in [$%06x] = %#08b:", counterAddr, want, fieldAddr, field))
		a.LDA_long(fieldAddr)
		a.CMP_imm8_b(field)
		a.BNE(fail)
		a.LDA_long(counterAddr)
		a.CMP_imm8_b(counter)
		a.BNE(fail)
		a.LDA_imm8_b(want)
		a.STA_long(counterAddr)
		a.LDA_imm8_b(0x01)
		a.STA_long(a.GetBase() + 0x02 + index)
		a.BRA(next)
		a.Label(fail)
		a.LDA_imm8_b(0x00)
		a.STA_long(a.GetBase() + 0x02 + index)
		a.Label(next)
		return
	}
}

// isDoorRandomizer reports whether the ROM is made by the Door Randomizer from version 1.3 on, whose SRAM layout differs
// from ALTTPR's in a few places. The ROM says so with its version (romDoorRandomizerVersion), whatever its title: the
// Overworld Randomizer and avianart.games make Door Randomizer ROMs titled e.g. "ORAVT_1_1_0bxpcyNmN". A ROM without
// the version is told by its title (isDoorRandomizerTitle).
func (g *Game) isDoorRandomizer() bool {
	return isDoorRandomizerROM(g.rom)
}

func isDoorRandomizerROM(rom *snes.ROM) bool {
	if version, ok := romDoorRandomizerVersion(rom); ok && version != "" {
		return isDoorRandomizerVersionAtLeast13(version)
	}
	return isDoorRandomizerTitle(rom.Header.Title[:])
}

// isDoorRandomizerVersionAtLeast13 reports whether a Door Randomizer version, e.g. "1.5.10-u", is 1.3 or later.
func isDoorRandomizerVersionAtLeast13(version string) bool {
	var major, minor int
	if n, _ := fmt.Sscanf(version, "%d.%d", &major, &minor); n < 2 {
		return false
	}
	return major > 1 || major == 1 && minor >= 3
}

// isDoorRandomizerTitle reports whether a ROM title is the Door Randomizer's from version 1.3 on: "DR" and the first
// three digits of its version, e.g. "DR151_1_1_288795599" for 1.5.10. Versions before October 2022 started with "ER"
// like the Entrance Randomizer, and until 1.3 (August 2023) kept DungeonLocationsChecked in bytes like ALTTPR.
func isDoorRandomizerTitle(t []byte) bool {
	if len(t) < 6 || t[5] != '_' || string(t[0:2]) != "DR" {
		return false
	}
	return string(t[2:5]) >= "130"
}

// dungeonLocationsChecked returns the SRAM offset and stride of DungeonLocationsChecked, the number of locations checked
// in each dungeon: bytes at $7EF4C0 in ALTTPR (z3randomizer v32), words at $7EF4B0 in the Door Randomizer.
func dungeonLocationsChecked(doors bool) (base, stride uint16) {
	if doors {
		return 0x4B0, 2
	}
	return 0x4C0, 1
}
