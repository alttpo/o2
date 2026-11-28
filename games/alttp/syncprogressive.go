package alttp

import (
	"encoding/binary"
	"fmt"
	"io"
	"math/rand"
	"sort"
	"strings"

	"github.com/alttpo/snes/asm"
)

// Progressive item synchronization (VT randomizers)
//
// The randomizers built on z3randomizer (ALTTPR, the Door and Entrance Randomizers) place progressive swords, shields,
// mails and gloves. Picking one up gives the next level after the one the player has: ResolveLootID reads
// HighestSword ($7EF417), HighestShield ($7EF422), HighestMail ($7EF46E, ArmorEquipment $7EF35B below the limit) or
// GloveEquipment ($7EF354). These used to be synced by taking the highest value, so two players who each found a
// progressive sword both stayed at the fighter sword: each had gone from 0 to 1. Every progressive item found by
// anyone should upgrade everybody, so the levels are synced like heart pieces (see synchearts.go), as per-player
// counters of *changes*, in message 0x26:
//
//   - Each player tracks `net[k]`: the cumulative number of levels item k went up during this sync session, not
//     counting sync writes, and broadcasts (session, net[], value[]) when it changes and every smallKeysRefresh sends.
//   - When a receiver sees a remote player's net[k] go up, it adds the difference to its own level (capped at the
//     item's highest level) with a routine that executes within a single game frame and reports the level it saw, so
//     it never clobbers a local change and never mistakes its own write for one. The first message from a remote
//     session only establishes a baseline.
//   - A player with no history (fresh session, game reloaded) catches up once by adopting the highest level of the
//     remote players on the same team.
//
// The routine also raises the equipment to the new level where it is below it (SwordEquipment $7EF359, ShieldEquipment
// $7EF35A, ArmorEquipment $7EF35B) and redraws the sword and shield graphics and palettes like the game does. The
// equipment itself is still synced by its highest value too, which also covers alttpo players, who don't send 0x26.
//
// A seed with non-progressive swords (a master sword found before a fighter sword) is the one case where the levels
// gained don't add up: 2 + 1 would make a tempered sword. The Door Randomizer and ALTTPR place progressive items unless
// told otherwise.
//
// Message 0x26 format (all integers little-endian):
//
//	uint32 session, uint8 count (4), then per item k (sword, shield, mail, gloves):
//	  int16 net    cumulative levels gained by that player this session
//	  uint8 value  current level; $FF if unknown or not synced
//	followed by the location counters (see synclocationcounters.go), which older versions skip by the message's length

const (
	progressiveSword = iota
	progressiveShield
	progressiveMail
	progressiveGloves
	progressiveCount
)

// progressiveUnknown is sent as the value of a level not yet read from the SNES or not synced:
const progressiveUnknown = 0xFF

type progressiveItem struct {
	name string
	// level is the SRAM offset of the level that the next progressive pickup is based on:
	level uint16
	// equipment is the SRAM offset of the equipment raised along with it, if not the level itself:
	equipment uint16
	max       uint8
	// names of levels 1..max:
	names []string
}

var progressiveItems = [progressiveCount]progressiveItem{
	{name: "sword", level: 0x417, equipment: 0x359, max: 4, names: vanillaItemNames[0x359]},
	{name: "shield", level: 0x422, equipment: 0x35A, max: 3, names: vanillaItemNames[0x35A]},
	{name: "mail", level: 0x46E, equipment: 0x35B, max: 2, names: vanillaItemNames[0x35B]},
	{name: "gloves", level: 0x354, max: 2, names: vanillaItemNames[0x354]},
}

// progressiveLocal tracks the local player's progressive item levels.
type progressiveLocal struct {
	// session uniquely identifies this player's sync session; changes on reset so remote baselines are re-established:
	session uint32

	// valid is true when observed holds a value read from the SNES while in a stable game state:
	valid [progressiveCount]bool
	// observed is the last known level, accounting for all local changes and sync writes:
	observed [progressiveCount]uint8
	// net is the number of levels the local player gained during this session:
	net [progressiveCount]int16
	// caughtUp is true once we adopted the group's level (or nobody had a higher one):
	caughtUp [progressiveCount]bool

	// pending is the number of levels gained by remote players not yet added to our SNES:
	pending [progressiveCount]int16
	// pendingFrom names the players pending was gained by, for the notification:
	pendingFrom [progressiveCount][]string
	// inflight is the update routine awaiting confirmation of execution, if any:
	inflight [progressiveCount]*progressiveUpdate
}

// progressiveRemote is the last progressive item state received from a remote player.
type progressiveRemote struct {
	valid   bool
	session uint32
	net     [progressiveCount]int16
	value   [progressiveCount]uint8

	// applied is the remote player's net[] already accounted for (applied to our SNES or taken as a baseline):
	applied [progressiveCount]int16
}

// progressiveSyncEnabled reports whether progressive item levels are synced as deltas: in VT randomizers, with items.
func (g *Game) progressiveSyncEnabled() bool {
	return g.SyncItems && g.isVTRandomizer()
}

// initProgressiveSync called from Reset(); starts a new progressive item sync session.
func (g *Game) initProgressiveSync() {
	ps := &g.progressive
	for k := range ps.inflight {
		if ps.inflight[k] != nil {
			ps.inflight[k].cancelled = true
		}
	}

	*ps = progressiveLocal{}
	for ps.session == 0 {
		ps.session = rand.Uint32()
	}
}

// invalidateProgressive forgets the observed levels so they are re-read from the SNES without counting any difference
// as a local change. When adopt is true, also catch up to the group's levels again.
func (g *Game) invalidateProgressive(adopt bool) {
	ps := &g.progressive
	for k := 0; k < progressiveCount; k++ {
		ps.valid[k] = false
		if ps.inflight[k] != nil {
			ps.inflight[k].cancelled = true
			ps.inflight[k] = nil
		}
		if adopt {
			ps.pending[k] = 0
			ps.pendingFrom[k] = nil
			ps.caughtUp[k] = false
		}
	}
}

// readProgressive samples the progressive item levels from WRAM and records any levels gained by the local player.
// Called when WRAM is read from the SNES.
func (g *Game) readProgressive() {
	local := g.local
	ps := &g.progressive

	if !g.isVTRandomizer() {
		return
	}
	// only sample during stable game states:
	if !(local.Module == 0x07 || local.Module == 0x09 || local.Module == 0x0B) || local.SubModule != 0 {
		return
	}

	for k := 0; k < progressiveCount; k++ {
		o := 0xF000 + progressiveItems[k].level
		if !g.wramFresh[o] || ps.inflight[k] != nil {
			// wait for the update to confirm; it accounts for any local changes made in the meantime:
			continue
		}

		v := g.wram[o]
		if !ps.valid[k] || v < ps.observed[k] {
			// first observation, or the game went back (debug, a reload): nothing to attribute:
			ps.valid[k] = true
			ps.observed[k] = v
			continue
		}
		if v == ps.observed[k] {
			continue
		}

		g.recordLocalProgressiveChange(k, int(v)-int(ps.observed[k]))
		ps.observed[k] = v
	}
}

func (g *Game) recordLocalProgressiveChange(k int, delta int) {
	if delta <= 0 {
		return
	}
	ps := &g.progressive
	ps.net[k] += int16(delta)
	g.log.Printf("alttp: progressive: local: %s %+d (net %+d)\n", progressiveItems[k].name, delta, ps.net[k])
}

// adoptProgressive makes a player with no history catch up to the group's levels. This only happens once per session
// (or after the game is reloaded) so that it never discards deltas during normal play.
func (g *Game) adoptProgressive() {
	ps := &g.progressive
	for k := 0; k < progressiveCount; k++ {
		if !ps.valid[k] || ps.caughtUp[k] || ps.inflight[k] != nil {
			continue
		}

		var highest *Player
		for _, p := range g.RemotePlayers() {
			if p.Team != g.local.Team {
				continue
			}
			rp := &p.Progressive
			if !rp.valid || rp.value[k] == progressiveUnknown {
				continue
			}
			if highest == nil || rp.value[k] > highest.Progressive.value[k] {
				highest = p
			}
		}
		if highest == nil {
			// no remote players with known levels yet:
			continue
		}

		ps.caughtUp[k] = true
		value := highest.Progressive.value[k]
		if value <= ps.observed[k] {
			continue
		}

		// replace any pending changes since the adopted value already includes them:
		ps.pending[k] = int16(value) - int16(ps.observed[k])
		ps.pendingFrom[k] = []string{highest.Name()}
		g.log.Printf("alttp: progressive: catch up to %s %d from player '%s'\n", progressiveItems[k].name, value, highest.Name())
	}
}

// progressiveUpdate is a generated update routine adding levels to a progressive item, awaiting confirmation.
type progressiveUpdate struct {
	g         *Game
	k         int
	delta     int16
	from      []string
	cancelled bool
}

func (u *progressiveUpdate) ConfirmAsmExecuted(index uint32, value uint8) {
	g := u.g
	ps := &g.progressive
	k := u.k
	if u.cancelled || ps.inflight[k] != u {
		return
	}
	ps.inflight[k] = nil

	it := &progressiveItems[k]

	// value is the level the routine saw right before adding to it; one above what we knew was gained by the local
	// player in the meantime:
	before := value
	if ps.valid[k] && before > ps.observed[k] {
		g.recordLocalProgressiveChange(k, int(before)-int(ps.observed[k]))
	}

	after := int(before) + int(u.delta)
	if after > int(it.max) {
		after = int(it.max)
	}
	ps.valid[k] = true
	ps.observed[k] = uint8(after)

	u.g.log.Printf("alttp: progressive: update: %s %d %+d -> %d\n", it.name, before, u.delta, after)
	if after > int(before) && len(u.from) > 0 {
		name := fmt.Sprintf("progressive %s", it.name)
		if after-1 < len(it.names) && it.names[after-1] != "" {
			name = it.names[after-1]
		}
		g.PushNotification(fmt.Sprintf("got %s from %s", name, strings.Join(u.from, ", ")))
	}
}

// AbortAsm is called when the update routine could not be confirmed to have executed.
func (u *progressiveUpdate) AbortAsm() {
	g := u.g
	ps := &g.progressive
	k := u.k
	if u.cancelled || ps.inflight[k] != u {
		return
	}
	ps.inflight[k] = nil

	// we cannot know whether the routine executed or not so re-read the level without attributing any change to the
	// local player and re-adopt the group's level:
	u.g.log.Printf("alttp: progressive: %s update aborted; re-syncing\n", progressiveItems[k].name)
	ps.valid[k] = false
	ps.pending[k] = 0
	ps.pendingFrom[k] = nil
	ps.caughtUp[k] = false
}

// generateProgressiveUpdate generates an update routine to add the levels of item k gained by remote players.
// It has no side effects; the caller must call begin() if the routine is emitted.
func (g *Game) generateProgressiveUpdate(k int, newEmitter func() *asm.Emitter, index uint32) (u *progressiveUpdate, a *asm.Emitter) {
	ps := &g.progressive
	if !ps.valid[k] || ps.inflight[k] != nil || ps.pending[k] <= 0 {
		return
	}
	it := &progressiveItems[k]
	if ps.observed[k] >= it.max {
		// nothing to add; forget what can't be applied:
		ps.pending[k] = 0
		ps.pendingFrom[k] = nil
		return
	}

	delta := ps.pending[k]
	if delta > int16(it.max) {
		delta = int16(it.max)
	}

	u = &progressiveUpdate{g: g, k: k, delta: delta, from: ps.pendingFrom[k]}

	levelAddr := 0x7EF000 + uint32(it.level)
	lbl := fmt.Sprintf("prog_%s", it.name)

	a = newEmitter()
	a.Comment(fmt.Sprintf("progressive %s %+d; report the level seen for confirmation:", it.name, delta))
	a.LDA_long(levelAddr)
	a.STA_long(a.GetBase() + 0x02 + index)
	a.CLC()
	a.ADC_imm8_b(uint8(delta))
	a.CMP_imm8_b(it.max + 1)
	a.BCC(lbl + "_ok")
	a.LDA_imm8_b(it.max)
	a.Label(lbl + "_ok")
	a.STA_long(levelAddr)
	if it.equipment != 0 {
		equipAddr := 0x7EF000 + uint32(it.equipment)
		a.Comment("raise the equipment to the new level:")
		a.CMP_long(equipAddr)
		a.BCC(lbl + "_equipped")
		a.BEQ(lbl + "_equipped")
		a.STA_long(equipAddr)
		a.Label(lbl + "_equipped")
	}
	switch k {
	case progressiveSword:
		a.Comment("decompress sword gfx:")
		a.JSL(g.romFunctions[fnDecompGfxSword])
		a.Comment("update sword palette:")
		a.JSL(g.romFunctions[fnUpdatePaletteSword])
	case progressiveShield:
		a.Comment("decompress shield gfx:")
		a.JSL(g.romFunctions[fnDecompGfxShield])
		a.Comment("update shield palette:")
		a.JSL(g.romFunctions[fnUpdatePaletteShield])
	case progressiveMail, progressiveGloves:
		a.Comment("update armor/gloves palette:")
		a.JSL(g.romFunctions[fnUpdatePaletteArmorGloves])
	}

	return
}

// begin marks the update as in flight once its routine has been emitted.
func (u *progressiveUpdate) begin() {
	ps := &u.g.progressive
	ps.inflight[u.k] = u
	ps.pending[u.k] -= u.delta
	if ps.pending[u.k] < 0 {
		ps.pending[u.k] = 0
	}
	ps.pendingFrom[u.k] = nil
	u.g.log.Printf("alttp: progressive: update: %s %+d\n", progressiveItems[u.k].name, u.delta)
}

func (g *Game) SerializeProgressive(w io.Writer) (err error) {
	ps := &g.progressive
	if err = binary.Write(w, binary.LittleEndian, uint8(MsgProgressive)); err != nil {
		return
	}
	if err = binary.Write(w, binary.LittleEndian, ps.session); err != nil {
		return
	}
	if err = binary.Write(w, binary.LittleEndian, uint8(progressiveCount)); err != nil {
		return
	}
	for k := 0; k < progressiveCount; k++ {
		if err = binary.Write(w, binary.LittleEndian, ps.net[k]); err != nil {
			return
		}
		value := ps.observed[k]
		if !ps.valid[k] || !g.progressiveSyncEnabled() {
			// don't let anyone adopt a value we haven't read yet:
			value = progressiveUnknown
		}
		if err = binary.Write(w, binary.LittleEndian, value); err != nil {
			return
		}
	}
	// the location counters follow; see synclocationcounters.go:
	return g.serializeLocationCounters(w)
}

func (g *Game) DeserializeProgressive(p *Player, r io.Reader) (err error) {
	var session uint32
	var count uint8
	if err = binary.Read(r, binary.LittleEndian, &session); err != nil {
		return fmt.Errorf("error deserializing progressive items: %w", err)
	}
	if err = binary.Read(r, binary.LittleEndian, &count); err != nil {
		return fmt.Errorf("error deserializing progressive items: %w", err)
	}

	var (
		net   [progressiveCount]int16
		value [progressiveCount]uint8
	)
	for k := range value {
		value[k] = progressiveUnknown
	}
	for k := 0; k < int(count); k++ {
		var n int16
		var v uint8
		if err = binary.Read(r, binary.LittleEndian, &n); err != nil {
			return fmt.Errorf("error deserializing progressive items: %w", err)
		}
		if err = binary.Read(r, binary.LittleEndian, &v); err != nil {
			return fmt.Errorf("error deserializing progressive items: %w", err)
		}
		if k < progressiveCount {
			net[k], value[k] = n, v
		}
	}

	rp := &p.Progressive
	newSession := !rp.valid || rp.session != session
	// the location counters follow; see synclocationcounters.go:
	if err = g.deserializeLocationCounters(p, r, newSession); err != nil {
		return
	}

	if p == g.local {
		return
	}

	if newSession {
		// first message from this session; only establish a baseline:
		*rp = progressiveRemote{valid: true, session: session, applied: net}
		g.log.Printf("alttp: progressive: player '%s' session %08x baseline\n", p.Name(), session)
	} else {
		for k := 0; k < progressiveCount; k++ {
			d := net[k] - rp.applied[k]
			if d == 0 {
				continue
			}
			rp.applied[k] = net[k]
			if d <= 0 || !g.progressiveSyncEnabled() || p.Team != g.local.Team {
				continue
			}
			ps := &g.progressive
			ps.pending[k] += d
			name := p.Name()
			from := ps.pendingFrom[k]
			i := sort.SearchStrings(from, name)
			if i >= len(from) || from[i] != name {
				from = append(from, "")
				copy(from[i+1:], from[i:])
				from[i] = name
			}
			ps.pendingFrom[k] = from
			g.log.Printf("alttp: progressive: remote: player '%s' %s %+d\n", name, progressiveItems[k].name, d)
		}
	}

	rp.net = net
	rp.value = value
	return
}
