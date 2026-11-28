package alttp

import (
	"encoding/binary"
	"fmt"
	"io"
	"sort"

	"github.com/alttpo/snes/asm"
	"o2/games"
)

// Item counter synchronization (VT randomizers)
//
// z3randomizer counts the locations checked in TotalItemCounter ($7EF423, a word): AddInventory adds one for every item
// received from a location, and the HUD shows it as "24/920" when the seed turns the counter on (ItemCounterHUD), and
// the seeds with the "collect all items" goal compare it with TotalItemCount. The locations themselves (chests, NPCs,
// heart pieces) are synced, so a location one player checked is gone for the others, but nothing added it to their
// counters: one player had 24/920 and the other 0/920.
//
// Taking the highest counter is no better: two players who each checked 12 different locations have checked 24. So the
// counter is synced like the progressive items (syncprogressive.go), as per-player counters of *changes*:
//
//   - Each player tracks `net`: the number the counter went up during this sync session, not counting sync writes.
//   - When a receiver sees a remote player's net go up, it adds the difference to its own counter with a routine that
//     executes within a single game frame and reports the counter it saw, so it never clobbers a local change and never
//     mistakes its own write for one. The first message from a remote session only establishes a baseline.
//   - A player with no history (fresh session, game reloaded) catches up once by adopting the highest counter of the
//     remote players on the same team.
//
// The routine sets UpdateHUDFlag ($7EBE00) so that the HUD draws the new count; z3randomizer only redraws its counters
// when that flag is set (since 2023; older versions draw the HUD every frame and don't use that address).
//
// The counter travels at the end of message 0x26 (see syncprogressive.go), after the progressive items, which older o2
// versions and alttpo skip by the message's length:
//
//	uint8 count (1), then per counter:
//	  int16  net    cumulative count added by that player this session
//	  uint16 value  current count; $FFFF if unknown or not synced

const (
	itemCounterOffs = uint16(0x423)
	itemCounterAddr = 0x7EF000 + uint32(itemCounterOffs)
	// updateHUDFlag is z3randomizer's UpdateHUDFlag, which makes NewDrawHud redraw its counters:
	updateHUDFlag = uint32(0x7EBE00)
	// itemCounterUnknown is sent as the value of a counter not yet read from the SNES or not synced:
	itemCounterUnknown = 0xFFFF
	// itemCounterMax caps the counter; seeds have fewer than a thousand locations (the HUD draws four digits):
	itemCounterMax = 9999
)

// itemCounterLocal tracks the local player's item counter.
type itemCounterLocal struct {
	// valid is true when observed holds a value read from the SNES while in a stable game state:
	valid bool
	// observed is the last known counter, accounting for all local changes and sync writes:
	observed uint16
	// net is the count the local player added during this session:
	net int16
	// caughtUp is true once we adopted the group's counter (or nobody had a higher one):
	caughtUp bool

	// pending is the count added by remote players not yet added to our SNES:
	pending int16
	// pendingFrom names the players pending was added by, for the log:
	pendingFrom []string
	// inflight is the update routine awaiting confirmation of execution, if any:
	inflight *itemCounterUpdate
}

// itemCounterRemote is the last item counter state received from a remote player.
type itemCounterRemote struct {
	// valid is true once the remote player's session sent its counter:
	valid bool
	net   int16
	value uint16
	// applied is the remote player's net already accounted for (applied to our SNES or taken as a baseline):
	applied int16
}

// itemCounterSyncEnabled reports whether the item counter is synced: in VT randomizers, with progress.
func (g *Game) itemCounterSyncEnabled() bool {
	return g.SyncProgress && g.isVTRandomizer()
}

// initItemCounterSync called from Reset(); starts a new item counter sync session (along with the progressive items').
func (g *Game) initItemCounterSync() {
	ic := &g.itemCounter
	if ic.inflight != nil {
		ic.inflight.cancelled = true
	}
	*ic = itemCounterLocal{}
}

// invalidateItemCounter forgets the observed counter so it is re-read from the SNES without counting any difference as
// a local change. When adopt is true, also catch up to the group's counter again.
func (g *Game) invalidateItemCounter(adopt bool) {
	ic := &g.itemCounter
	ic.valid = false
	if ic.inflight != nil {
		ic.inflight.cancelled = true
		ic.inflight = nil
	}
	if adopt {
		ic.pending = 0
		ic.pendingFrom = nil
		ic.caughtUp = false
	}
}

// readItemCounter samples the item counter from WRAM and records any count added by the local player. Called when
// WRAM is read from the SNES.
func (g *Game) readItemCounter() {
	local := g.local
	ic := &g.itemCounter

	if !g.isVTRandomizer() {
		return
	}
	// only sample during stable game states:
	if !(local.Module == 0x07 || local.Module == 0x09 || local.Module == 0x0B) || local.SubModule != 0 {
		return
	}

	o := 0xF000 + uint32(itemCounterOffs)
	if !g.wramFresh[o] || !g.wramFresh[o+1] || ic.inflight != nil {
		// wait for the update to confirm; it accounts for any local changes made in the meantime:
		return
	}

	v := binary.LittleEndian.Uint16(g.wram[o : o+2])
	if !ic.valid || v < ic.observed {
		// first observation, or the counter went back (a refund, debug, a reload): nothing to attribute:
		ic.valid = true
		ic.observed = v
		return
	}
	if v == ic.observed {
		return
	}

	g.recordLocalItemCounterChange(int(v) - int(ic.observed))
	ic.observed = v
}

func (g *Game) recordLocalItemCounterChange(delta int) {
	if delta <= 0 {
		return
	}
	ic := &g.itemCounter
	ic.net += int16(delta)
	g.log.Printf("alttp: item counter: local: %+d (net %+d)\n", delta, ic.net)
}

// adoptItemCounter makes a player with no history catch up to the group's counter. This only happens once per session
// (or after the game is reloaded) so that it never discards deltas during normal play.
func (g *Game) adoptItemCounter() {
	ic := &g.itemCounter
	if !ic.valid || ic.caughtUp || ic.inflight != nil {
		return
	}

	var highest *Player
	for _, p := range g.RemotePlayers() {
		if p.Team != g.local.Team {
			continue
		}
		rc := &p.ItemCounter
		if !rc.valid || rc.value == itemCounterUnknown {
			continue
		}
		if highest == nil || rc.value > highest.ItemCounter.value {
			highest = p
		}
	}
	if highest == nil {
		// no remote players with known counters yet:
		return
	}

	ic.caughtUp = true
	value := highest.ItemCounter.value
	if value <= ic.observed {
		return
	}

	// replace any pending changes since the adopted value already includes them:
	ic.pending = int16(value) - int16(ic.observed)
	ic.pendingFrom = []string{highest.Name()}
	g.log.Printf("alttp: item counter: catch up to %d from player '%s'\n", value, highest.Name())
}

// itemCounterUpdate is a generated update routine adding to the item counter, awaiting confirmation.
type itemCounterUpdate struct {
	g         *Game
	delta     int16
	from      []string
	cancelled bool

	// the routine reports the counter it saw in two bytes; lo is the first, confirmed by itemCounterLow:
	lo uint8
}

// itemCounterLow receives the low byte of the counter the routine reports; the update itself is confirmed with the
// high byte that follows.
type itemCounterLow struct{ u *itemCounterUpdate }

func (l itemCounterLow) ConfirmAsmExecuted(index uint32, value uint8) { l.u.lo = value }

func (u *itemCounterUpdate) ConfirmAsmExecuted(index uint32, value uint8) {
	g := u.g
	ic := &g.itemCounter
	if u.cancelled || ic.inflight != u {
		return
	}
	ic.inflight = nil

	// before is the counter the routine saw right before adding to it; any more than what we knew was added by the
	// local player in the meantime:
	before := uint16(u.lo) | uint16(value)<<8
	if ic.valid && before > ic.observed {
		g.recordLocalItemCounterChange(int(before) - int(ic.observed))
	}

	after := int(before) + int(u.delta)
	if after > itemCounterMax {
		after = itemCounterMax
	}
	if int(before) > after {
		after = int(before)
	}
	ic.valid = true
	ic.observed = uint16(after)

	g.log.Printf("alttp: item counter: update: %d %+d -> %d from %v\n", before, u.delta, after, u.from)
}

// AbortAsm is called when the update routine could not be confirmed to have executed.
func (u *itemCounterUpdate) AbortAsm() {
	g := u.g
	ic := &g.itemCounter
	if u.cancelled || ic.inflight != u {
		return
	}
	ic.inflight = nil

	// we cannot know whether the routine executed or not so re-read the counter without attributing any change to the
	// local player and re-adopt the group's counter:
	g.log.Printf("alttp: item counter: update aborted; re-syncing\n")
	ic.valid = false
	ic.pending = 0
	ic.pendingFrom = nil
	ic.caughtUp = false
}

// generateItemCounterUpdate generates an update routine, in the 8-bit section, to add the count added by remote players,
// and the confirmers for its two report bytes. It has no side effects; the caller must call begin() if the routine is
// emitted.
func (g *Game) generateItemCounterUpdate(newEmitter func() *asm.Emitter, index uint32) (u *itemCounterUpdate, a *asm.Emitter, confirmers []games.AsmExecConfirmer) {
	ic := &g.itemCounter
	if !ic.valid || ic.inflight != nil || ic.pending <= 0 {
		return
	}
	if ic.observed >= itemCounterMax {
		// nothing to add; forget what can't be applied:
		ic.pending = 0
		ic.pendingFrom = nil
		return
	}

	delta := ic.pending
	if delta > itemCounterMax {
		delta = itemCounterMax
	}

	u = &itemCounterUpdate{g: g, delta: delta, from: ic.pendingFrom}

	a = newEmitter()
	a.Comment(fmt.Sprintf("item counter %+d, capped at %d; report the counter seen for confirmation (two bytes):", delta, itemCounterMax))
	a.REP(0x20)
	a.LDA_long(itemCounterAddr)
	a.STA_long(a.GetBase() + 0x02 + index)
	a.CLC()
	a.ADC_imm16_w(uint16(delta))
	a.BCS("itemctr_max")
	a.CMP_imm16_w(itemCounterMax + 1)
	a.BCC("itemctr_ok")
	a.Label("itemctr_max")
	a.LDA_imm16_w(itemCounterMax)
	a.Label("itemctr_ok")
	a.STA_long(itemCounterAddr)
	a.SEP(0x20)
	a.Comment("redraw the HUD's counters:")
	a.LDA_imm8_b(0x01)
	a.STA_long(updateHUDFlag)

	confirmers = append(confirmers, itemCounterLow{u}, u)
	return
}

// begin marks the update as in flight once its routine has been emitted.
func (u *itemCounterUpdate) begin() {
	ic := &u.g.itemCounter
	ic.inflight = u
	ic.pending -= u.delta
	if ic.pending < 0 {
		ic.pending = 0
	}
	ic.pendingFrom = nil
	u.g.log.Printf("alttp: item counter: update: %+d\n", u.delta)
}

// serializeItemCounter writes the item counter at the end of message 0x26.
func (g *Game) serializeItemCounter(w io.Writer) (err error) {
	ic := &g.itemCounter
	if err = binary.Write(w, binary.LittleEndian, uint8(1)); err != nil {
		return
	}
	if err = binary.Write(w, binary.LittleEndian, ic.net); err != nil {
		return
	}
	value := ic.observed
	if !ic.valid || !g.itemCounterSyncEnabled() {
		// don't let anyone adopt a value we haven't read yet:
		value = itemCounterUnknown
	}
	return binary.Write(w, binary.LittleEndian, value)
}

// deserializeItemCounter reads the item counter at the end of message 0x26, if there; newSession is true when the
// message is the first of the remote player's session.
func (g *Game) deserializeItemCounter(p *Player, r io.Reader, newSession bool) (err error) {
	var count uint8
	if err = binary.Read(r, binary.LittleEndian, &count); err != nil {
		if err == io.EOF {
			// an older o2 or alttpo, which doesn't send the counter:
			return nil
		}
		return fmt.Errorf("error deserializing item counter: %w", err)
	}

	net, value := int16(0), uint16(itemCounterUnknown)
	for k := 0; k < int(count); k++ {
		var n int16
		var v uint16
		if err = binary.Read(r, binary.LittleEndian, &n); err != nil {
			return fmt.Errorf("error deserializing item counter: %w", err)
		}
		if err = binary.Read(r, binary.LittleEndian, &v); err != nil {
			return fmt.Errorf("error deserializing item counter: %w", err)
		}
		if k == 0 {
			net, value = n, v
		}
	}
	if count == 0 || p == g.local {
		return
	}

	rc := &p.ItemCounter
	if newSession || !rc.valid {
		// first counter from this session; only establish a baseline:
		*rc = itemCounterRemote{valid: true, applied: net}
	} else if d := net - rc.applied; d != 0 {
		rc.applied = net
		if d > 0 && g.itemCounterSyncEnabled() && p.Team == g.local.Team {
			ic := &g.itemCounter
			ic.pending += d
			name := p.Name()
			from := ic.pendingFrom
			i := sort.SearchStrings(from, name)
			if i >= len(from) || from[i] != name {
				from = append(from, "")
				copy(from[i+1:], from[i:])
				from[i] = name
			}
			ic.pendingFrom = from
			g.log.Printf("alttp: item counter: remote: player '%s' %+d\n", name, d)
		}
	}
	rc.net = net
	rc.value = value
	return
}
