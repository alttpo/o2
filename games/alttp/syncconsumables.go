package alttp

import (
	"encoding/binary"
	"fmt"
	"io"
	"math/rand"

	"github.com/alttpo/snes/asm"
	"o2/games"
)

// Consumable synchronization: rupees, bombs and arrows
//
// The consumables go up (picked up, bought, refilled) and down (spent, used) at any time by any player, like small
// keys, so they are synced the same way (see syncsmallkeys.go), as per-player counters of *changes*, and shared with
// alttpo's Consumables.as in message 0x24. Each consumable has its own sync setting (SyncRupees, SyncBombs, SyncArrows):
//
//   - Each player tracks `net[k]`: the cumulative sum of the changes the local player made to consumable k during this
//     sync session, not counting sync writes, and broadcasts (session, net[], value[], timestamp[]) when it changes and
//     every smallKeysRefresh sends. While a consumable's sync is off its net does not change and its value is sent as
//     unknown; turning it on catches up to the group's count again.
//   - When a receiver with that consumable's sync on sees a remote player's net[k] change, it adds the difference to
//     its own count with a routine that executes within a single game frame and reports the count it saw, so it never
//     clobbers a local change and never mistakes its own write for one. The first message from a remote session only
//     establishes a baseline.
//   - A player with no history (fresh session, game reloaded, sync just turned on) catches up once by adopting the
//     count of the remote player that most recently changed it (or the highest count if nobody has changed it yet).
//
// The counts:
//
//   - Rupees: $7EF360, the 16-bit goal the shown count ($7EF362) counts towards. Picking up or spending rupees changes
//     the goal right away. The HUD's refill logic caps it at 999 (9999 in randomizers), read from the ROM; the count is
//     taken as at most that, so the capping is not a change.
//   - Bombs: $7EF343. Picking up bombs adds to the bomb refill counter ($7EF375), which adds a bomb a frame while below
//     the capacity: the capacity upgrade level $7EF370 in the vanilla game (10, 15, ... 50) and $7EF370 itself in
//     randomizers. Each bomb added is a change.
//   - Arrows: $7EF377, like bombs, with the arrow refill counter $7EF376 and the capacity $7EF371 (30, 35, ... 70 in
//     the vanilla game). The bow ($7EF340: 1 or 3 without arrows, 2 or 4 with) is updated when a sync write takes the
//     count to or from zero, as the game's Hud_RefreshIcon would. The archery game (sprite $65) sets the arrows back to
//     the count it saved every frame, so the arrows are neither sampled nor written while one is active.
//
// Sync writes are capped at the capacity, and at zero: a remote player spending more than we have is lost.
//
// Message 0x24 format (all integers little-endian):
//
//	uint32 session, uint8 count (3), then per consumable k (rupees, bombs, arrows):
//	  int32  net        cumulative change made by that player this session
//	  uint16 value      current count; $FFFF if unknown or not synced
//	  uint32 timestamp  server time in msec (truncated to 32 bits) of the last change; 0 if none this session

const (
	consumableRupees = iota
	consumableBombs
	consumableArrows
	consumableCount
)

// consumableUnknown is sent as the value of a count not yet read from the SNES or not synced:
const consumableUnknown = 0xFFFF

// consumableSkipped is reported by the arrows routine when it did not run because the archery game is active:
const consumableSkipped = 0xFF

var consumableNames = [consumableCount]string{"rupees", "bombs", "arrows"}

// the vanilla game's capacities for each upgrade level of $7EF370 and $7EF371:
var (
	vanillaMaxBombs  = [8]uint8{10, 15, 20, 25, 30, 35, 40, 50}
	vanillaMaxArrows = [8]uint8{30, 35, 40, 45, 50, 55, 60, 70}
)

// rupeeLimitLDA is the `LDA.w #999` of the HUD's refill logic that caps the rupees (randomizers change it to 9999):
const rupeeLimitLDA = uint32(0x0DDBF0)

const vanillaRupeeLimit = 999

// consumablesLocal tracks the local player's consumable state.
type consumablesLocal struct {
	// session uniquely identifies this player's sync session; changes on reset so remote baselines are re-established:
	session uint32

	// enabled is each consumable's sync setting when last sampled, to catch up when it is turned on:
	enabled [consumableCount]bool
	// valid is true when observed holds a value read from the SNES while in a stable game state:
	valid [consumableCount]bool
	// observed is the last known count, accounting for all local changes and sync writes:
	observed [consumableCount]uint16
	// net is the cumulative sum of changes made by the local player during this session:
	net [consumableCount]int32
	// ts is the server time (msec) of the last change to the count; 0 means no change during this session:
	ts [consumableCount]uint32
	// caughtUp is true once we have either adopted the group's count or had any activity this session:
	caughtUp [consumableCount]bool

	// pending is the sum of remote changes not yet applied to our SNES:
	pending [consumableCount]int32
	// inflight is the update routine awaiting confirmation of execution, if any:
	inflight [consumableCount]*consumableUpdate
}

// consumablesRemote is the last consumable state received from a remote player.
type consumablesRemote struct {
	valid   bool
	session uint32
	net     [consumableCount]int32
	value   [consumableCount]uint16
	ts      [consumableCount]uint32

	// applied is the remote player's net[] already accounted for (applied to our SNES or taken as a baseline):
	applied [consumableCount]int32
}

// consumableSyncEnabled reports whether consumable k is synced.
func (g *Game) consumableSyncEnabled(k int) bool {
	switch k {
	case consumableRupees:
		return g.SyncRupees
	case consumableBombs:
		return g.SyncBombs
	case consumableArrows:
		return g.SyncArrows
	}
	return false
}

// anyConsumableSyncEnabled reports whether any consumable is synced, to send message 0x24 only then.
func (g *Game) anyConsumableSyncEnabled() bool {
	return g.SyncRupees || g.SyncBombs || g.SyncArrows
}

// rupeeLimit returns the most rupees the game holds, from the ROM's HUD refill logic.
func (g *Game) rupeeLimit() uint16 {
	if op, ok := g.romU8(rupeeLimitLDA); !ok || op != 0xA9 {
		return vanillaRupeeLimit
	}
	v, ok := g.romU16(rupeeLimitLDA + 1)
	if !ok || v == 0 || v > 9999 {
		return vanillaRupeeLimit
	}
	return v
}

// consumableMax returns the most of consumable k the local player can hold now.
func (g *Game) consumableMax(k int) uint16 {
	switch k {
	case consumableRupees:
		return g.rupeeLimit()
	case consumableBombs, consumableArrows:
		level := g.wram[0xF370+k-consumableBombs]
		if g.isVTRandomizer() {
			// randomizers keep the capacity itself:
			return uint16(level)
		}
		if level > 7 {
			level = 7
		}
		if k == consumableBombs {
			return uint16(vanillaMaxBombs[level])
		}
		return uint16(vanillaMaxArrows[level])
	}
	return 0
}

// consumableValue reads consumable k's count from WRAM.
func (g *Game) consumableValue(k int) uint16 {
	switch k {
	case consumableRupees:
		v := g.wramU16(0xF360)
		if limit := g.rupeeLimit(); v > limit {
			// the refill logic caps the goal once the count shown reaches it:
			v = limit
		}
		return v
	case consumableBombs:
		return uint16(g.wram[0xF343])
	case consumableArrows:
		return uint16(g.wram[0xF377])
	}
	return 0
}

// archeryGameActive reports whether an archery game sprite ($65) is active, which pins the arrow count.
func (g *Game) archeryGameActive() bool {
	for i := 0; i < 0x10; i++ {
		if g.wram[0x0DD0+i] != 0 && g.wram[0x0E20+i] == 0x65 {
			return true
		}
	}
	return false
}

// initConsumablesSync called from Reset(); starts a new consumable sync session.
func (g *Game) initConsumablesSync() {
	c := &g.consumables
	for k := range c.inflight {
		if c.inflight[k] != nil {
			c.inflight[k].cancelled = true
		}
	}

	*c = consumablesLocal{}
	for c.session == 0 {
		c.session = rand.Uint32()
	}
}

// invalidateConsumable forgets consumable k's observed count so it is re-read from the SNES without counting any
// difference as a local change. When adopt is true, also catch up to the group's count again.
func (g *Game) invalidateConsumable(k int, adopt bool) {
	c := &g.consumables
	c.valid[k] = false
	if c.inflight[k] != nil {
		c.inflight[k].cancelled = true
		c.inflight[k] = nil
	}
	if adopt {
		c.ts[k] = 0
		c.pending[k] = 0
		c.caughtUp[k] = false
	}
}

// invalidateConsumables invalidates all consumables; see invalidateConsumable.
func (g *Game) invalidateConsumables(adopt bool) {
	for k := 0; k < consumableCount; k++ {
		g.invalidateConsumable(k, adopt)
	}
}

// readConsumables samples the consumable counts from WRAM and records any changes made by the local player.
// Called when WRAM is read from the SNES.
func (g *Game) readConsumables() {
	local := g.local
	c := &g.consumables

	for k := 0; k < consumableCount; k++ {
		enabled := g.consumableSyncEnabled(k)
		if enabled != c.enabled[k] {
			c.enabled[k] = enabled
			// re-read the count and catch up to the group's, so that remote players don't apply the changes made while
			// sync was off and we get the ones they made:
			g.invalidateConsumable(k, true)
		}
	}

	// only sample during stable game states:
	if !(local.Module == 0x07 || local.Module == 0x09 || local.Module == 0x0B) || local.SubModule != 0 {
		return
	}
	if !g.wramFresh[0xF343] || !g.wramFresh[0xF360] || !g.wramFresh[0xF361] || !g.wramFresh[0xF377] {
		return
	}

	nowTs := uint32(0)
	for k := 0; k < consumableCount; k++ {
		if !c.enabled[k] {
			continue
		}
		if c.inflight[k] != nil {
			// wait for the update to confirm; it accounts for any local changes made in the meantime:
			continue
		}
		if k == consumableArrows && g.archeryGameActive() {
			continue
		}

		v := g.consumableValue(k)
		if !c.valid[k] {
			// first observation; nothing to attribute:
			c.valid[k] = true
			c.observed[k] = v
			continue
		}
		if v == c.observed[k] {
			continue
		}

		if nowTs == 0 {
			nowTs = timestampFromTime(g.ServerSNESTimestamp())
		}
		g.recordLocalConsumableChange(k, int(v)-int(c.observed[k]), nowTs)
		c.observed[k] = v
	}
}

func (g *Game) recordLocalConsumableChange(k int, delta int, ts uint32) {
	c := &g.consumables
	if delta == 0 {
		return
	}
	c.net[k] += int32(delta)
	if ts == 0 {
		ts = 1
	}
	c.ts[k] = ts
	c.caughtUp[k] = true
	g.log.Printf("alttp: consumables: local: %s %+d (net %+d)\n", consumableNames[k], delta, c.net[k])
}

// adoptConsumables makes a player with no history catch up to the group's current counts. This only happens once per
// session (or after the game is reloaded or sync is turned on) so that it never discards deltas during normal play.
func (g *Game) adoptConsumables() {
	c := &g.consumables
	remotePlayers := g.RemotePlayers()

	for k := 0; k < consumableCount; k++ {
		if !c.enabled[k] || !c.valid[k] || c.caughtUp[k] || c.inflight[k] != nil {
			continue
		}

		// find the remote player that changed the count most recently, else the one with the highest count:
		var latest, highest *Player
		for _, p := range remotePlayers {
			if p.Team != g.local.Team {
				continue
			}
			rc := &p.Consumables
			if !rc.valid || rc.value[k] == consumableUnknown {
				continue
			}
			if rc.ts[k] != 0 && (latest == nil || rc.ts[k] > latest.Consumables.ts[k]) {
				latest = p
			}
			if highest == nil || rc.value[k] > highest.Consumables.value[k] {
				highest = p
			}
		}
		if highest == nil {
			// no remote players with known counts yet:
			continue
		}

		c.caughtUp[k] = true

		winner := latest
		if winner == nil {
			if highest.Consumables.value[k] <= c.observed[k] {
				continue
			}
			winner = highest
		} else {
			c.ts[k] = winner.Consumables.ts[k]
		}

		value := winner.Consumables.value[k]
		// replace any pending changes since the adopted value already includes them:
		c.pending[k] = int32(value) - int32(c.observed[k])
		if c.pending[k] != 0 {
			g.log.Printf("alttp: consumables: catch up %s = %d from player '%s'\n", consumableNames[k], value, winner.Name())
		}
	}
}

// consumableUpdate is a generated update routine for a single consumable awaiting execution confirmation.
type consumableUpdate struct {
	g     *Game
	k     int
	delta int32
	// max is the capacity the routine caps the count at:
	max       uint16
	cancelled bool

	// the rupees routine reports the 16-bit count it saw in two bytes; lo is the first, confirmed by consumableLow:
	lo uint8
}

// consumableLow receives the low byte of the count the rupees routine reports, which takes two report bytes; the
// update itself is confirmed with the high byte that follows.
type consumableLow struct{ u *consumableUpdate }

func (l consumableLow) ConfirmAsmExecuted(index uint32, value uint8) { l.u.lo = value }

// clampConsumable caps v at [0, max], reporting whether it was below 0.
func clampConsumable(v int, max uint16) (clamped uint16, underflow bool) {
	if v < 0 {
		return 0, true
	}
	if v > int(max) {
		return max, false
	}
	return uint16(v), false
}

func (u *consumableUpdate) ConfirmAsmExecuted(index uint32, value uint8) {
	g := u.g
	c := &g.consumables
	if u.cancelled || c.inflight[u.k] != u {
		return
	}
	c.inflight[u.k] = nil

	k := u.k
	name := consumableNames[k]

	var before uint16
	if k == consumableRupees {
		before = uint16(u.lo) | uint16(value)<<8
		if limit := g.rupeeLimit(); before > limit {
			before = limit
		}
	} else {
		if k == consumableArrows && value == consumableSkipped {
			// the archery game is active; apply the change later:
			c.pending[k] += u.delta
			u.g.log.Printf("alttp: consumables: update: %s %+d skipped in the archery game\n", name, u.delta)
			return
		}
		before = uint16(value)
	}

	nowTs := timestampFromTime(g.ServerSNESTimestamp())

	// before is the count the routine saw right before applying the delta. Any difference from what we last observed
	// was made by the local player in the meantime:
	if c.valid[k] {
		g.recordLocalConsumableChange(k, int(before)-int(c.observed[k]), nowTs)
	}

	after, underflow := clampConsumable(int(before)+int(u.delta), u.max)
	c.valid[k] = true
	c.observed[k] = after
	if nowTs == 0 {
		nowTs = 1
	}
	c.ts[k] = nowTs
	c.caughtUp[k] = true

	u.g.log.Printf("alttp: consumables: update: %s %d %+d -> %d\n", name, before, u.delta, after)
	if underflow {
		u.g.log.Printf("alttp: consumables: %s spent more than we had\n", name)
	}
}

// AbortAsm is called when the update routine could not be confirmed to have executed.
func (u *consumableUpdate) AbortAsm() {
	g := u.g
	c := &g.consumables
	if u.cancelled || c.inflight[u.k] != u {
		return
	}
	c.inflight[u.k] = nil

	// we cannot know whether the routine executed or not so re-read the count without attributing any change to the
	// local player and re-adopt the group's count:
	u.g.log.Printf("alttp: consumables: update for %s aborted; re-syncing\n", consumableNames[u.k])
	c.valid[u.k] = false
	c.ts[u.k] = 0
	c.pending[u.k] = 0
	c.caughtUp[u.k] = false
}

// generateConsumableUpdate generates an update routine to apply the pending remote changes of consumable k, in the
// 8-bit section, and the confirmers for its report bytes: two for the rupees, one otherwise. It has no side effects;
// the caller must call begin() if the routine is emitted.
func (g *Game) generateConsumableUpdate(k int, newEmitter func() *asm.Emitter, index uint32) (u *consumableUpdate, a *asm.Emitter, confirmers []games.AsmExecConfirmer) {
	c := &g.consumables
	if !c.enabled[k] || !c.valid[k] || c.inflight[k] != nil || c.pending[k] == 0 {
		return
	}

	max := g.consumableMax(k)
	delta := c.pending[k]
	if delta > int32(max) {
		delta = int32(max)
	} else if delta < -int32(max) {
		delta = -int32(max)
	}
	if delta == 0 {
		// no capacity (randomizers without bombs); nothing can be added:
		if c.pending[k] > 0 {
			c.pending[k] = 0
		}
		return
	}

	u = &consumableUpdate{g: g, k: k, delta: delta, max: max}
	report := func(a *asm.Emitter) uint32 { return a.GetBase() + 0x02 + index }
	lbl := func(s string) string { return fmt.Sprintf("cons%d_%s", k, s) }

	a = newEmitter()
	a.Comment(fmt.Sprintf("adjust %s by %+d, capped at [0, %d]:", consumableNames[k], delta, max))

	if k == consumableRupees {
		a.REP(0x20)
		a.LDA_long(0x7EF360)
		a.Comment("report the rupees before adjustment for confirmation (two bytes):")
		a.STA_long(report(a))
		a.CMP_imm16_w(max)
		a.BCC(lbl("in"))
		a.LDA_imm16_w(max)
		a.Label(lbl("in"))
		a.CLC()
		if delta > 0 {
			a.ADC_imm16_w(uint16(delta))
			a.CMP_imm16_w(max + 1)
			a.BCC(lbl("ok"))
			a.LDA_imm16_w(max)
		} else {
			// adding the two's complement sets carry when there is no borrow:
			a.ADC_imm16_w(uint16(0x10000 + int(delta)))
			a.BCS(lbl("ok"))
			a.LDA_imm16_w(0)
		}
		a.Label(lbl("ok"))
		a.STA_long(0x7EF360)
		a.SEP(0x20)
		confirmers = append(confirmers, consumableLow{u}, u)
		return
	}

	addr := uint32(0x7EF343)
	if k == consumableArrows {
		addr = 0x7EF377
		a.Comment("not in the archery game (sprite $65), which sets the arrows back every frame:")
		a.LDX_imm8_b(0x0F)
		a.Label(lbl("loop"))
		a.LDA_abs_x(0x0DD0)
		a.BEQ(lbl("next"))
		a.LDA_abs_x(0x0E20)
		a.CMP_imm8_b(0x65)
		a.BEQ(lbl("skip"))
		a.Label(lbl("next"))
		a.DEX()
		a.BPL(lbl("loop"))
	}

	a.LDA_long(addr)
	a.Comment("report the count before adjustment for confirmation:")
	a.STA_long(report(a))
	a.CLC()
	if delta > 0 {
		a.ADC_imm8_b(uint8(delta))
		a.BCS(lbl("max"))
		a.CMP_imm8_b(uint8(max))
		a.BCC(lbl("ok"))
		a.BEQ(lbl("ok"))
		a.Label(lbl("max"))
		a.LDA_imm8_b(uint8(max))
	} else {
		a.ADC_imm8_b(uint8(256 + int(delta)))
		a.BCS(lbl("ok"))
		a.LDA_imm8_b(0)
	}
	a.Label(lbl("ok"))
	a.STA_long(addr)

	if k == consumableArrows {
		a.Comment("the bow with or without arrows (1, 3 without; 2, 4 with), as Hud_RefreshIcon sets it:")
		a.LDA_long(0x7EF340)
		a.BEQ(lbl("done"))
		a.DEC()
		a.AND_imm8_b(0x02)
		a.INC()
		a.PHA()
		a.LDA_long(addr)
		a.BEQ(lbl("none"))
		a.PLA()
		a.INC()
		a.BRA(lbl("bow"))
		a.Label(lbl("none"))
		a.PLA()
		a.Label(lbl("bow"))
		a.STA_long(0x7EF340)
		a.BRA(lbl("done"))

		a.Label(lbl("skip"))
		a.LDA_imm8_b(consumableSkipped)
		a.STA_long(report(a))
		a.Label(lbl("done"))
	}

	confirmers = append(confirmers, u)
	return
}

// begin marks the update as in flight once its routine has been emitted.
func (u *consumableUpdate) begin() {
	c := &u.g.consumables
	c.inflight[u.k] = u
	c.pending[u.k] -= u.delta
	u.g.log.Printf("alttp: consumables: update: %s %+d\n", consumableNames[u.k], u.delta)
}

func (g *Game) SerializeConsumables(w io.Writer) (err error) {
	c := &g.consumables
	if err = binary.Write(w, binary.LittleEndian, uint8(MsgConsumables)); err != nil {
		return
	}
	if err = binary.Write(w, binary.LittleEndian, c.session); err != nil {
		return
	}
	if err = binary.Write(w, binary.LittleEndian, uint8(consumableCount)); err != nil {
		return
	}
	for k := 0; k < consumableCount; k++ {
		if err = binary.Write(w, binary.LittleEndian, c.net[k]); err != nil {
			return
		}
		value, ts := c.observed[k], c.ts[k]
		if !c.enabled[k] || !c.valid[k] {
			// don't let anyone adopt a value we haven't read yet or don't sync:
			value, ts = consumableUnknown, 0
		}
		if err = binary.Write(w, binary.LittleEndian, value); err != nil {
			return
		}
		if err = binary.Write(w, binary.LittleEndian, ts); err != nil {
			return
		}
	}
	return
}

func (g *Game) DeserializeConsumables(p *Player, r io.Reader) (err error) {
	var session uint32
	var count uint8
	if err = binary.Read(r, binary.LittleEndian, &session); err != nil {
		return fmt.Errorf("error deserializing consumables: %w", err)
	}
	if err = binary.Read(r, binary.LittleEndian, &count); err != nil {
		return fmt.Errorf("error deserializing consumables: %w", err)
	}

	var (
		net   [consumableCount]int32
		value [consumableCount]uint16
		ts    [consumableCount]uint32
	)
	for k := range value {
		value[k] = consumableUnknown
	}
	for k := 0; k < int(count); k++ {
		var n int32
		var v uint16
		var t uint32
		if err = binary.Read(r, binary.LittleEndian, &n); err != nil {
			return fmt.Errorf("error deserializing consumables: %w", err)
		}
		if err = binary.Read(r, binary.LittleEndian, &v); err != nil {
			return fmt.Errorf("error deserializing consumables: %w", err)
		}
		if err = binary.Read(r, binary.LittleEndian, &t); err != nil {
			return fmt.Errorf("error deserializing consumables: %w", err)
		}
		if k < consumableCount {
			net[k], value[k], ts[k] = n, v, t
		}
	}

	if p == g.local {
		return
	}

	rc := &p.Consumables
	if !rc.valid || rc.session != session {
		// first message from this session; only establish a baseline:
		*rc = consumablesRemote{valid: true, session: session, applied: net}
		g.log.Printf("alttp: consumables: player '%s' session %08x baseline\n", p.Name(), session)
	} else {
		c := &g.consumables
		for k := 0; k < consumableCount; k++ {
			d := net[k] - rc.applied[k]
			if d == 0 {
				continue
			}
			rc.applied[k] = net[k]
			if !g.consumableSyncEnabled(k) || p.Team != g.local.Team {
				continue
			}
			c.pending[k] += d
			g.log.Printf("alttp: consumables: remote: player '%s' %s %+d\n", p.Name(), consumableNames[k], d)
		}
	}

	rc.net = net
	rc.value = value
	rc.ts = ts
	return
}
