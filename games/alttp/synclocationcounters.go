package alttp

import (
	"encoding/binary"
	"fmt"
	"io"
	"sort"

	"github.com/alttpo/snes/asm"
	"o2/games"
)

// Location counters synchronization (VT randomizers)
//
// z3randomizer counts the locations checked: in TotalItemCounter ($7EF423, a word), which AddInventory adds one to for
// every item received from a location and the HUD shows as "24/920" when the seed turns the counter on (ItemCounterHUD),
// and which the "collect all items" goal compares with TotalItemCount; and in DungeonLocationsChecked, the locations
// checked in each dungeon (DungeonIncrement), which the HUD shows inside a dungeon: bytes at $7EF4C0 in ALTTPR, words
// at $7EF4B0 in the Door Randomizer (see dungeonLocationsChecked). The locations themselves (chests, NPCs, heart pieces)
// are synced, so a location one player checked is gone for the others, but nothing added it to their total: one player
// had 24/920 and the other 0/920. The dungeon counters used to be synced by their highest value, which is no better:
// two players who each checked 2 different chests in a dungeon have checked 4. The same goes for the triforce pieces
// found (GoalCounter, $7EF418, a word, which the HUD shows and the triforce hunt goals compare with
// GoalItemRequirement), the keys found in each dungeon's chests (DungeonCollectedKeys, $7EF4E0, a byte per dungeon,
// which the HUD shows) and, in the Door Randomizer, the keys of all kinds found in each dungeon
// (DungeonAllCollectedKeys, $7EF4F1, a byte per dungeon from Hyrule Castle on), all of which used to be synced by their
// highest value or not at all.
//
// A triforce piece received from another player doesn't finish a hunt by itself: the game checks GoalCounter when a
// piece is picked up or turned in, so the player who goes over the requirement this way finishes it with the next
// piece or turn-in.
//
// So the counters are synced like the progressive items (syncprogressive.go), as per-player counters of *changes*:
//
//   - Each player tracks `net[k]`: the number counter k went up during this sync session, not counting sync writes.
//   - When a receiver sees a remote player's net[k] go up, it adds the difference to its own counter with a routine
//     that executes within a single game frame and reports the counter it saw, so it never clobbers a local change and
//     never mistakes its own write for one. The first message from a remote session only establishes a baseline.
//   - A player with no history (fresh session, game reloaded) catches up once by adopting the highest counter of the
//     remote players on the same team.
//
// The routine sets UpdateHUDFlag ($7EBE00) so that the HUD draws the new count; z3randomizer only redraws its counters
// when that flag is set (since 2023; older versions draw the HUD every frame and don't use that address).
//
// The counters travel at the end of message 0x26 (see syncprogressive.go), after the progressive items, which older o2
// versions skip by the message's length:
//
//	uint8 count (43), then per counter k: the total, the locations checked in each dungeon from Sewers to Ganon's
//	Tower, the triforce pieces, the chest keys of each dungeon from Sewers to Ganon's Tower, and the keys of all kinds
//	of each dungeon from Hyrule Castle to Ganon's Tower (Door Randomizer only; $FFFF elsewhere):
//	  int16  net    cumulative count added by that player this session
//	  uint16 value  current count; $FFFF if unknown or not synced

const (
	// locationCounterTotal is the index of TotalItemCounter; the dungeons' follow:
	locationCounterTotal    = 0
	locationCounterDungeons = 1
	// locationCounterGoal is the index of GoalCounter, the triforce pieces; the dungeons' chest keys follow, and then
	// the Door Randomizer's keys of all kinds per dungeon:
	locationCounterGoal      = locationCounterDungeons + 0xE
	locationCounterChestKeys = locationCounterGoal + 1
	locationCounterAllKeys   = locationCounterChestKeys + 0xE
	locationCounterCount     = locationCounterAllKeys + 0xD

	totalItemCounterOffs = uint16(0x423)
	goalCounterOffs      = uint16(0x418)
	// DungeonCollectedKeys, a byte per dungeon from Sewers to Ganon's Tower:
	chestKeysOffs = uint16(0x4E0)
	// DungeonAllCollectedKeys, a byte per dungeon from Hyrule Castle to Ganon's Tower (Door Randomizer):
	allKeysOffs = uint16(0x4F1)
	// updateHUDFlag is z3randomizer's UpdateHUDFlag, which makes NewDrawHud redraw its counters; $7E1E03 in versions
	// from June 2023 to January 2024, which Game.updateHUDFlag has from the ROM (underworldmap.FindUpdateHUDFlag):
	updateHUDFlag = uint32(0x7EBE00)
	// locationCounterUnknown is sent as the value of a counter not yet read from the SNES or not synced:
	locationCounterUnknown = 0xFFFF
)

// locationCounter is where a counter is in SRAM.
type locationCounter struct {
	name string
	offs uint16
	// wide is true for a word, false for a byte:
	wide bool
	// max caps the counter; seeds have fewer than a thousand locations (the HUD draws four digits), and fewer than 256
	// in a dungeon:
	max uint16
	// present is false for a counter the ROM doesn't have:
	present bool
	// setting is the sync setting the counter is synced with:
	setting *bool
}

// initLocationCounters sets where the ROM's location counters are.
func (g *Game) initLocationCounters() {
	c := &g.locCounterSlots
	doors := g.isDoorRandomizer()
	c[locationCounterTotal] = locationCounter{
		name: "locations checked", offs: totalItemCounterOffs, wide: true, max: 9999, present: true, setting: &g.SyncProgress,
	}
	base, stride := dungeonLocationsChecked(doors)
	for d := 0; d < 0xE; d++ {
		c[locationCounterDungeons+d] = locationCounter{
			name:    fmt.Sprintf("%s location checks", dungeonNames[d]),
			offs:    base + uint16(d)*stride,
			wide:    stride == 2,
			max:     255,
			present: true,
			setting: &g.SyncProgress,
		}
	}
	c[locationCounterGoal] = locationCounter{
		name: "triforce pieces", offs: goalCounterOffs, wide: true, max: 9999, present: true, setting: &g.SyncItems,
	}
	for d := 0; d < 0xE; d++ {
		c[locationCounterChestKeys+d] = locationCounter{
			name:    fmt.Sprintf("%s chest keys", dungeonNames[d]),
			offs:    chestKeysOffs + uint16(d),
			max:     255,
			present: true,
			setting: &g.SyncProgress,
		}
	}
	for d := 0; d < 0xD; d++ {
		c[locationCounterAllKeys+d] = locationCounter{
			name:    fmt.Sprintf("%s keys", dungeonNames[d+1]),
			offs:    allKeysOffs + uint16(d),
			max:     255,
			present: doors,
			setting: &g.SyncProgress,
		}
	}
}

// locationCounterEnabled reports whether counter k is synced: the ROM has it, and its setting is on.
func (g *Game) locationCounterEnabled(k int) bool {
	c := &g.locCounterSlots[k]
	return g.locationCountersSyncEnabled() && c.present && c.setting != nil && *c.setting
}

// locationCountersLocal tracks the local player's location counters.
type locationCountersLocal struct {
	// valid is true when observed holds a value read from the SNES while in a stable game state:
	valid [locationCounterCount]bool
	// observed is the last known counter, accounting for all local changes and sync writes:
	observed [locationCounterCount]uint16
	// net is the count the local player added during this session:
	net [locationCounterCount]int16
	// caughtUp is true once we adopted the group's counter (or nobody had a higher one):
	caughtUp [locationCounterCount]bool

	// pending is the count added by remote players not yet added to our SNES:
	pending [locationCounterCount]int16
	// pendingFrom names the players pending was added by, for the log:
	pendingFrom [locationCounterCount][]string
	// inflight is the update routine awaiting confirmation of execution, if any:
	inflight [locationCounterCount]*locationCounterUpdate
}

// locationCountersRemote is the last location counters state received from a remote player.
type locationCountersRemote struct {
	// valid is true for the counters the remote player's session sent:
	valid [locationCounterCount]bool
	net   [locationCounterCount]int16
	value [locationCounterCount]uint16
	// applied is the remote player's net already accounted for (applied to our SNES or taken as a baseline):
	applied [locationCounterCount]int16
}

// locationCountersSyncEnabled reports whether the location counters can be synced: in VT randomizers. Each is synced
// with its own setting; see locationCounterEnabled.
func (g *Game) locationCountersSyncEnabled() bool {
	return g.isVTRandomizer()
}

// initLocationCountersSync called from Reset(); starts a new location counters sync session (along with the
// progressive items').
func (g *Game) initLocationCountersSync() {
	lc := &g.locCounters
	for k := range lc.inflight {
		if lc.inflight[k] != nil {
			lc.inflight[k].cancelled = true
		}
	}
	*lc = locationCountersLocal{}
	g.initLocationCounters()
}

// invalidateLocationCounters forgets the observed counters so they are re-read from the SNES without counting any
// difference as a local change. When adopt is true, also catch up to the group's counters again.
func (g *Game) invalidateLocationCounters(adopt bool) {
	lc := &g.locCounters
	for k := 0; k < locationCounterCount; k++ {
		lc.valid[k] = false
		if lc.inflight[k] != nil {
			lc.inflight[k].cancelled = true
			lc.inflight[k] = nil
		}
		if adopt {
			lc.pending[k] = 0
			lc.pendingFrom[k] = nil
			lc.caughtUp[k] = false
		}
	}
}

// readLocationCounters samples the location counters from WRAM and records any count added by the local player.
// Called when WRAM is read from the SNES.
func (g *Game) readLocationCounters() {
	local := g.local
	lc := &g.locCounters

	if !g.isVTRandomizer() {
		return
	}
	// only sample during stable game states:
	if !(local.Module == 0x07 || local.Module == 0x09 || local.Module == 0x0B) || local.SubModule != 0 {
		return
	}

	counters := &g.locCounterSlots
	for k := 0; k < locationCounterCount; k++ {
		c := &counters[k]
		if !c.present {
			continue
		}
		o := 0xF000 + uint32(c.offs)
		if !g.wramFresh[o] || (c.wide && !g.wramFresh[o+1]) || lc.inflight[k] != nil {
			// wait for the update to confirm; it accounts for any local changes made in the meantime:
			continue
		}

		v := uint16(g.wram[o])
		if c.wide {
			v = binary.LittleEndian.Uint16(g.wram[o : o+2])
		}
		if !lc.valid[k] || v < lc.observed[k] {
			// first observation, or the counter went back (a refund, debug, a reload): nothing to attribute:
			lc.valid[k] = true
			lc.observed[k] = v
			continue
		}
		if v == lc.observed[k] {
			continue
		}

		g.recordLocalLocationCounterChange(k, int(v)-int(lc.observed[k]))
		lc.observed[k] = v
	}
}

func (g *Game) recordLocalLocationCounterChange(k int, delta int) {
	if delta <= 0 {
		return
	}
	lc := &g.locCounters
	lc.net[k] += int16(delta)
	g.log.Printf("alttp: location counters: local: %s %+d (net %+d)\n", g.locCounterSlots[k].name, delta, lc.net[k])
}

// adoptLocationCounters makes a player with no history catch up to the group's counters. This only happens once per
// session (or after the game is reloaded) so that it never discards deltas during normal play.
func (g *Game) adoptLocationCounters() {
	lc := &g.locCounters
	for k := 0; k < locationCounterCount; k++ {
		if !lc.valid[k] || lc.caughtUp[k] || lc.inflight[k] != nil || !g.locationCounterEnabled(k) {
			continue
		}

		var highest *Player
		for _, p := range g.RemotePlayers() {
			if p.Team != g.local.Team {
				continue
			}
			rc := &p.LocationCounters
			if !rc.valid[k] || rc.value[k] == locationCounterUnknown {
				continue
			}
			if highest == nil || rc.value[k] > highest.LocationCounters.value[k] {
				highest = p
			}
		}
		if highest == nil {
			// no remote players with known counters yet:
			continue
		}

		lc.caughtUp[k] = true
		value := highest.LocationCounters.value[k]
		if value <= lc.observed[k] {
			continue
		}

		// replace any pending changes since the adopted value already includes them:
		lc.pending[k] = int16(value) - int16(lc.observed[k])
		lc.pendingFrom[k] = []string{highest.Name()}
		g.log.Printf("alttp: location counters: catch up to %s %d from player '%s'\n", g.locCounterSlots[k].name, value, highest.Name())
	}
}

// locationCounterUpdate is a generated update routine adding to a location counter, awaiting confirmation.
type locationCounterUpdate struct {
	g         *Game
	k         int
	delta     int16
	from      []string
	cancelled bool

	// a word counter's routine reports the counter it saw in two bytes; lo is the first, confirmed by
	// locationCounterLow:
	lo uint8
}

// locationCounterLow receives the low byte of the word counter the routine reports; the update itself is confirmed
// with the high byte that follows.
type locationCounterLow struct{ u *locationCounterUpdate }

func (l locationCounterLow) ConfirmAsmExecuted(index uint32, value uint8) { l.u.lo = value }

func (u *locationCounterUpdate) ConfirmAsmExecuted(index uint32, value uint8) {
	g := u.g
	lc := &g.locCounters
	k := u.k
	if u.cancelled || lc.inflight[k] != u {
		return
	}
	lc.inflight[k] = nil
	c := &g.locCounterSlots[k]

	// before is the counter the routine saw right before adding to it; any more than what we knew was added by the
	// local player in the meantime:
	before := uint16(value)
	if c.wide {
		before = uint16(u.lo) | uint16(value)<<8
	}
	if lc.valid[k] && before > lc.observed[k] {
		g.recordLocalLocationCounterChange(k, int(before)-int(lc.observed[k]))
	}

	after := int(before) + int(u.delta)
	if after > int(c.max) {
		after = int(c.max)
	}
	if int(before) > after {
		after = int(before)
	}
	lc.valid[k] = true
	lc.observed[k] = uint16(after)

	g.log.Printf("alttp: location counters: update: %s %d %+d -> %d from %v\n", c.name, before, u.delta, after, u.from)
}

// AbortAsm is called when the update routine could not be confirmed to have executed.
func (u *locationCounterUpdate) AbortAsm() {
	g := u.g
	lc := &g.locCounters
	k := u.k
	if u.cancelled || lc.inflight[k] != u {
		return
	}
	lc.inflight[k] = nil

	// we cannot know whether the routine executed or not so re-read the counter without attributing any change to the
	// local player and re-adopt the group's counter:
	g.log.Printf("alttp: location counters: %s update aborted; re-syncing\n", g.locCounterSlots[k].name)
	lc.valid[k] = false
	lc.pending[k] = 0
	lc.pendingFrom[k] = nil
	lc.caughtUp[k] = false
}

// generateLocationCounterUpdate generates an update routine, in the 8-bit section, to add the count added by remote
// players to counter k, and the confirmers for its report bytes: two for a word, one for a byte. It has no side
// effects; the caller must call begin() if the routine is emitted.
func (g *Game) generateLocationCounterUpdate(k int, newEmitter func() *asm.Emitter, index uint32) (u *locationCounterUpdate, a *asm.Emitter, confirmers []games.AsmExecConfirmer) {
	lc := &g.locCounters
	if !lc.valid[k] || lc.inflight[k] != nil || lc.pending[k] <= 0 || !g.locationCounterEnabled(k) {
		return
	}
	c := &g.locCounterSlots[k]
	if lc.observed[k] >= c.max {
		// nothing to add; forget what can't be applied:
		lc.pending[k] = 0
		lc.pendingFrom[k] = nil
		return
	}

	delta := lc.pending[k]
	if delta > int16(c.max) {
		delta = int16(c.max)
	}

	u = &locationCounterUpdate{g: g, k: k, delta: delta, from: lc.pendingFrom[k]}

	addr := 0x7EF000 + uint32(c.offs)
	lbl := func(s string) string { return fmt.Sprintf("locctr%d_%s", k, s) }

	a = newEmitter()
	if c.wide {
		a.Comment(fmt.Sprintf("%s %+d, capped at %d; report the counter seen for confirmation (two bytes):", c.name, delta, c.max))
		a.REP(0x20)
		a.LDA_long(addr)
		a.STA_long(a.GetBase() + 0x02 + index)
		a.CLC()
		a.ADC_imm16_w(uint16(delta))
		a.BCS(lbl("max"))
		a.CMP_imm16_w(c.max + 1)
		a.BCC(lbl("ok"))
		a.Label(lbl("max"))
		a.LDA_imm16_w(c.max)
		a.Label(lbl("ok"))
		a.STA_long(addr)
		a.SEP(0x20)
		confirmers = append(confirmers, locationCounterLow{u}, u)
	} else {
		a.Comment(fmt.Sprintf("%s %+d, capped at %d; report the counter seen for confirmation:", c.name, delta, c.max))
		a.LDA_long(addr)
		a.STA_long(a.GetBase() + 0x02 + index)
		a.CLC()
		a.ADC_imm8_b(uint8(delta))
		a.BCC(lbl("ok"))
		a.LDA_imm8_b(uint8(c.max))
		a.Label(lbl("ok"))
		a.STA_long(addr)
		confirmers = append(confirmers, u)
	}
	a.Comment("redraw the HUD's counters:")
	a.LDA_imm8_b(0x01)
	a.STA_long(u.g.updateHUDFlag)
	return
}

// begin marks the update as in flight once its routine has been emitted.
func (u *locationCounterUpdate) begin() {
	lc := &u.g.locCounters
	k := u.k
	lc.inflight[k] = u
	lc.pending[k] -= u.delta
	if lc.pending[k] < 0 {
		lc.pending[k] = 0
	}
	lc.pendingFrom[k] = nil
	u.g.log.Printf("alttp: location counters: update: %s %+d\n", u.g.locCounterSlots[k].name, u.delta)
}

// serializeLocationCounters writes the location counters at the end of message 0x26.
func (g *Game) serializeLocationCounters(w io.Writer) (err error) {
	lc := &g.locCounters
	if err = binary.Write(w, binary.LittleEndian, uint8(locationCounterCount)); err != nil {
		return
	}
	for k := 0; k < locationCounterCount; k++ {
		if err = binary.Write(w, binary.LittleEndian, lc.net[k]); err != nil {
			return
		}
		value := lc.observed[k]
		if !lc.valid[k] || !g.locationCounterEnabled(k) {
			// don't let anyone adopt a value we haven't read yet:
			value = locationCounterUnknown
		}
		if err = binary.Write(w, binary.LittleEndian, value); err != nil {
			return
		}
	}
	return
}

// deserializeLocationCounters reads the location counters at the end of message 0x26, if there; newSession is true
// when the message is the first of the remote player's session.
func (g *Game) deserializeLocationCounters(p *Player, r io.Reader, newSession bool) (err error) {
	var count uint8
	if err = binary.Read(r, binary.LittleEndian, &count); err != nil {
		if err == io.EOF {
			// an older o2, or an alttpo, which doesn't send the counters:
			return nil
		}
		return fmt.Errorf("error deserializing location counters: %w", err)
	}

	var (
		sent  [locationCounterCount]bool
		net   [locationCounterCount]int16
		value [locationCounterCount]uint16
	)
	for k := 0; k < int(count); k++ {
		var n int16
		var v uint16
		if err = binary.Read(r, binary.LittleEndian, &n); err != nil {
			return fmt.Errorf("error deserializing location counters: %w", err)
		}
		if err = binary.Read(r, binary.LittleEndian, &v); err != nil {
			return fmt.Errorf("error deserializing location counters: %w", err)
		}
		if k < locationCounterCount {
			sent[k], net[k], value[k] = true, n, v
		}
	}
	if p == g.local {
		return
	}

	rc := &p.LocationCounters
	if newSession {
		*rc = locationCountersRemote{}
	}
	for k := 0; k < locationCounterCount; k++ {
		if !sent[k] {
			rc.valid[k] = false
			continue
		}
		if !rc.valid[k] {
			// first counter from this session; only establish a baseline:
			rc.valid[k], rc.applied[k] = true, net[k]
		} else if d := net[k] - rc.applied[k]; d != 0 {
			rc.applied[k] = net[k]
			if d > 0 && g.locationCounterEnabled(k) && p.Team == g.local.Team {
				lc := &g.locCounters
				lc.pending[k] += d
				name := p.Name()
				from := lc.pendingFrom[k]
				i := sort.SearchStrings(from, name)
				if i >= len(from) || from[i] != name {
					from = append(from, "")
					copy(from[i+1:], from[i:])
					from[i] = name
				}
				lc.pendingFrom[k] = from
				g.log.Printf("alttp: location counters: remote: player '%s' %s %+d\n", name, g.locCounterSlots[k].name, d)
			}
		}
		rc.net[k] = net[k]
		rc.value[k] = value[k]
	}
	return
}
