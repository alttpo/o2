package alttp

import (
	"encoding/binary"
	"fmt"

	"github.com/alttpo/snes/asm"
	"o2/snes"
)

// Pot shuffle and enemy drop shuffle (VT randomizers)
//
// With pot shuffle (the Door Randomizer's pottery modes, ALTTPR's and the Door Randomizer's key drop shuffle), the
// items under pots and the items enemies drop are locations. z3randomizer keeps which ones were collected outside the
// usual save area, in its expanded SRAM at $7F6000: RoomPotData ($7F6018), a word of bits per room, one per pot of the
// room's pot table (set by RevealPotItem when a pot's item is revealed, and by MarkSRAMForItem when a key under a pot is
// picked up), and SpriteDropData ($7F6268), a word of bits per room, one per enemy that drops an item (set by
// MarkSRAMForItem and IncrementCountForMinor). The game checks them as the room loads (CheckIfPotIsSpecial draws a
// plain pot for a collected one), as an item would spawn (ShouldSpawnItem) and before counting a location
// (RevealPotItem). o2 didn't sync them, so a pot or enemy item one player collected was there for the others to collect
// again.
//
// The bits only ever get set, so they are synced by OR: every player's tables are sent as SRAM messages (alttpo's
// offsets, which put $7F6000 at $500: RoomPotData at $518, SpriteDropData at $768, as alttpo's Door Randomizer mapping
// sends them), and the bits other players on the team have that the local player hasn't are ORed into its tables with
// a routine that reads, ORs and writes each word within a frame, so it never clears a bit the game just set.
//
// The tables are read in chunks, one each SRAM read cycle (every 8 frames), so all of them every 40 frames. A word is
// only merged once its chunk was read since the game was loaded, and is updated in our copy as soon as the routine is
// emitted, so it is not emitted again; a routine that didn't run leaves the bits missing in the next read of its chunk,
// which emits it again.

const (
	// potTablesAddr is RoomPotData, followed by SpriteDropData:
	potTablesAddr = uint32(0x7F6018)
	// potTablesSize is the size of both tables, a word per room each:
	potTablesSize = 2 * 2 * 0x128
	// potTablesWRAM is the tables' index in g.wram, which holds $7E0000-$7FFFFF:
	potTablesWRAM = potTablesAddr - 0x7E0000
	// potTablesSRAMOffs is the tables' offset in the SRAM message (alttpo's offsets, which put $7F6000 at $500):
	potTablesSRAMOffs = uint16(0x500 + (potTablesAddr - 0x7F6000))

	// potReadChunk is the size of the reads of the tables:
	potReadChunk = 0xF0
	// potMaxWordsPerUpdate limits the words merged in one update routine:
	potMaxWordsPerUpdate = 8
)

// potsLocal tracks the local player's pot tables.
type potsLocal struct {
	// next is the chunk to read next:
	next int
	// known is true for the bytes read since the game was loaded:
	known [potTablesSize]bool
}

// potSyncEnabled reports whether the pot shuffle tables are synced: in VT randomizers, with the underworld.
func (g *Game) potSyncEnabled() bool {
	return g.SyncUnderworld && g.isVTRandomizer()
}

// invalidatePots forgets what was read of the tables; called when a game may have been loaded.
func (g *Game) invalidatePots() {
	g.pots.known = [potTablesSize]bool{}
}

// enqueuePotsRead reads the next chunk of the tables. Called from the SRAM read cycle.
func (g *Game) enqueuePotsRead(q []snes.Read) []snes.Read {
	if !g.potSyncEnabled() {
		return q
	}
	ps := &g.pots
	o := ps.next * potReadChunk
	if o >= potTablesSize {
		ps.next, o = 0, 0
	}
	size := potTablesSize - o
	if size > potReadChunk {
		size = potReadChunk
	}
	ps.next++
	return g.readEnqueue(q, 0xF50000+potTablesWRAM+uint32(o), uint8(size), nil)
}

// readPots records which bytes of the tables were read this frame. Called when WRAM is read from the SNES.
func (g *Game) readPots() {
	if !g.isVTRandomizer() {
		return
	}
	ps := &g.pots
	for i := 0; i < potTablesSize; i++ {
		if g.wramFresh[potTablesWRAM+uint32(i)] {
			ps.known[i] = true
		}
	}
}

// potsUpdate is a generated update routine merging pot table words; it needs no confirmation.
type potsUpdate struct {
	words []int
	bits  []uint16
}

// generatePotsUpdate generates an update routine, in the 8-bit section, ORing the bits remote players on the team have
// into the local tables, for at most potMaxWordsPerUpdate words that fit in room bytes. It has no side effects; the
// caller must call begin() if the routine is emitted.
func (g *Game) generatePotsUpdate(newEmitter func() *asm.Emitter, room int) (u *potsUpdate, a *asm.Emitter) {
	if !g.potSyncEnabled() || !g.local.IsInGame() {
		return
	}
	ps := &g.pots
	local := g.local
	remotes := g.RemotePlayers()

	const wordSize = 15
	for w := 0; w < potTablesSize/2; w++ {
		i := w * 2
		if !ps.known[i] || !ps.known[i+1] {
			continue
		}
		have := binary.LittleEndian.Uint16(local.Pots.data[i : i+2])
		var want uint16
		for _, p := range remotes {
			if p.Team != local.Team || !p.Pots.fresh[i] || !p.Pots.fresh[i+1] {
				continue
			}
			want |= binary.LittleEndian.Uint16(p.Pots.data[i : i+2])
		}
		if want&^have == 0 {
			continue
		}
		if u == nil {
			u = &potsUpdate{}
			a = newEmitter()
		}
		if (len(u.words)+1)*wordSize > room {
			break
		}
		addr := potTablesAddr + uint32(i)
		table, roomIndex := "RoomPotData", w
		if w >= 0x128 {
			table, roomIndex = "SpriteDropData", w-0x128
		}
		a.Comment(fmt.Sprintf("%s room $%03x |= $%04x:", table, roomIndex, want&^have))
		a.REP(0x20)
		a.LDA_long(addr)
		a.ORA_imm16_w(want &^ have)
		a.STA_long(addr)
		a.SEP(0x20)
		u.words = append(u.words, i)
		u.bits = append(u.bits, want&^have)
		if len(u.words) >= potMaxWordsPerUpdate {
			break
		}
	}
	if u != nil && len(u.words) == 0 {
		return nil, nil
	}
	return
}

// begin marks the words merged in our copy of the tables once the routine has been emitted.
func (u *potsUpdate) begin(g *Game) {
	data := g.local.Pots.data
	for j, i := range u.words {
		v := binary.LittleEndian.Uint16(data[i:i+2]) | u.bits[j]
		binary.LittleEndian.PutUint16(data[i:i+2], v)
	}
	g.log.Printf("alttp: pots: merged %d words\n", len(u.words))
}

// sendPots sends the parts of the tables that changed since they were last sent.
func (g *Game) sendPots() {
	if !g.potSyncEnabled() {
		return
	}
	g.sendSRAMChanges(&g.sendState.pots, [][2]uint16{
		{potTablesSRAMOffs, potTablesSRAMOffs + potTablesSize/2},
		{potTablesSRAMOffs + potTablesSize/2, potTablesSRAMOffs + potTablesSize},
	}, 2)
}
