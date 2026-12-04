package alttp

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"o2/client/protocol05"
	"o2/games"
	"slices"
	"sync/atomic"
	"time"
)

// Networking: o2-server protocol 0x05 (see o2-server's PROTOCOL05.md and client/protocol05).
//
// The client joins a group with join-group (group, name and the info blob joinInfo) and resends it every netResend
// until the join-ack for the current joinSeq arrives. The server keeps the group and sector the client is in, so
// broadcasts carry neither: the local player's sector is sent with join-sector (or leave-sector when it has none),
// resent until acked. Other players' names and info come in player-info; a relay from a player whose player-info
// hasn't arrived asks for it with who-is. A player that left (player-left) keeps its slot for playerGrace, during
// which late relays from it are dropped.
//
// A spectator (games.Client.Spectator) joins with protocol05.JoinSpectator: the server hides it and drops anything it
// would relay. o2 doesn't rely on that alone: in spectator mode every outbound packet passes spectatorAllowed in
// sendRaw, and game broadcasts aren't sent at all (see spectate.go). A spectator is in the sectors of the players it
// watches, with set-sectors; a server that supports it says so in the join-ack (AckMultiSector).

const (
	// netResend is how often unacked joins and sectors are resent:
	netResend = 100 * time.Millisecond
	// authNotifyEvery is how often a refused password is shown again:
	authNotifyEvery = 8 * time.Second
	// whoIsResend is how often who-is is sent for the same player:
	whoIsResend = 500 * time.Millisecond
	// playerGrace is how long a slot whose player left is reserved; the server reserves it as long:
	playerGrace = 10 * time.Second
	// echoFastSamples is how many echoes are sent every 500 ms after a join, before slowing down to every 2 s:
	echoFastSamples = 30
	// spectatorNoGroupRetry is how long a spectator waits to join again after a join-nak saying there's no group:
	spectatorNoGroupRetry = 3 * time.Second
)

type gameMessage interface {
	SendToClient(c games.Client)
}

// netState is the local client's protocol 0x05 state.
type netState struct {
	sessionID uint64

	// the join last sent, and whether it was acked:
	joinSeq   uint8
	joinSent  time.Time
	joinAcked bool
	sentGroup string
	sentName  string
	sentInfo  string
	// the password the join was made with, see protocol05's auth.go:
	sentPassword string
	// whether the join last sent asked to be a spectator, and whether the server took it as one:
	sentSpectator bool
	spectator     bool
	// the server supports set-sectors and broadcast-sectors (the join-ack's AckMultiSector):
	multiSector bool
	// the server supports set-watching, broadcast-watchers and watched (AckWatch):
	watchSupported bool
	// a spectator join found no group; the next one waits until then:
	noGroupUntil time.Time
	// the server refused the password (or lack of one), or can't take a spectator; no more joins until the group,
	// password or spectator setting changes:
	authBlocked bool
	// what to tell the player about it, and when it was last told:
	authMsg      string
	authNotified time.Time

	// the sectors last sent (none: leave-sector), and whether they were acked:
	sectorSeq   uint8
	sectorSet   bool
	sectors     []uint32
	sectorSent  time.Time
	sectorAcked bool

	// the players the Spectate views watch, by index, as last sent (set-watching), and whether that was acked; see
	// tickWatch:
	watchSeq   uint8
	watchSet   bool
	watching   []uint16
	watchSent  time.Time
	watchAcked bool
	// watchedAny is whether this session ever watched anyone: until then the server's set is empty, as o2's is:
	watchedAny bool
	// watchers is how many clients watch the local player, as the server last said (watched, echo-reply):
	watchers int

	// the packets the spectator gate refused, by kind and in all (see sendRaw):
	refused      [256]atomic.Int64
	refusedTotal atomic.Int64

	// echoes received since the last join, and slowbeats since the last echo sent:
	echoes     int
	echoTicks  int
	graceUntil [MaxPlayers]time.Time
	whoIsSent  [MaxPlayers]time.Time
	// what each player's player-info said; kept here rather than in Player since a group reset clears the players:
	info [MaxPlayers]netPlayerInfo
	// the group info is for:
	infoGroup string
}

// netPlayerInfo is what a player's player-info said.
type netPlayerInfo struct {
	known      bool
	compatible bool
	name       string
	team       uint8
}

func newSessionID() uint64 {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return uint64(time.Now().UnixNano())
	}
	return binary.LittleEndian.Uint64(b[:])
}

// broadcastSector returns the server sector for a player location. It matches alttpo's `broadcast_sector()` so that o2
// and alttpo players in the same place share a sector: all underworld rooms are in the same sector regardless of the
// light/dark world bit.
func broadcastSector(location uint32) uint32 {
	if location&0x010000 != 0 {
		location &= 0x01FFFF
	}
	return location
}

// joinInfo is the info blob of the local player's join-group: the game protocol version and the team.
func (g *Game) joinInfo() []byte {
	return []byte{SerializationVersion, g.LocalPlayer().Team}
}

// sendRaw sends a complete packet to the server. In spectator mode only the kinds spectatorAllowed lists go out.
func (g *Game) sendRaw(kind string, pkt []byte) {
	c := g.client
	if c == nil || !c.IsConnected() {
		return
	}
	if g.spectating() {
		k, _, err := protocol05.Header(pkt)
		if err != nil || !spectatorAllowed(k) {
			g.refuse(k)
			return
		}
	}
	g.recordSent(kind, false, nil, nil, len(pkt)+udpIPv4Overhead)
	c.Write() <- pkt
}

// spectatorAllowed reports whether a spectator may send a packet of kind: only the control packets that keep it in
// the group and its sectors, and fact downloads.
func spectatorAllowed(kind protocol05.Kind) bool {
	switch kind {
	case protocol05.JoinGroup, protocol05.LeaveGroup, protocol05.JoinSector, protocol05.LeaveSector,
		protocol05.SetSectors, protocol05.SetWatching, protocol05.Echo, protocol05.WhoIs, protocol05.FactGet:
		return true
	}
	return false
}

// refuse counts a packet the spectator gate didn't send, and logs the first of each kind.
func (g *Game) refuse(kind protocol05.Kind) {
	ns := &g.net
	if ns.refused[kind].Add(1) == 1 {
		g.log.Printf("alttp: spectator: refused to send %s\n", kind)
	}
	ns.refusedTotal.Add(1)
}

// spectating reports whether o2 is in spectator mode: it joins as a spectator, never sends anything the players see
// and doesn't use the SNES.
func (g *Game) spectating() bool {
	c := g.client
	return c != nil && c.Spectator()
}

// netJoined reports whether the server acked our current join, as a player or as a spectator.
func (g *Game) netJoined() bool {
	ns := &g.net
	return ns.joinAcked && (ns.spectator || g.local.Index() >= 0)
}

// tickNet resends the join and the sector until they are acked, and starts a new join when the group, name or team
// changed. Called on the fastbeat and once per frame sent.
func (g *Game) tickNet(now time.Time) {
	c := g.client
	if c == nil || !c.IsConnected() {
		return
	}
	ns := &g.net
	local := g.LocalPlayer()
	group, info, password, spectator := string(c.Group()), string(g.joinInfo()), c.Password(), c.Spectator()
	if group != ns.sentGroup || local.NameF != ns.sentName || info != ns.sentInfo || password != ns.sentPassword ||
		spectator != ns.sentSpectator {
		ns.joinSeq++
		ns.joinAcked = false
		ns.joinSent = time.Time{}
		ns.noGroupUntil = time.Time{}
		if group != ns.sentGroup || password != ns.sentPassword || spectator != ns.sentSpectator {
			ns.authBlocked = false
		}
		ns.sentGroup, ns.sentName, ns.sentInfo, ns.sentPassword = group, local.NameF, info, password
		ns.sentSpectator = spectator
	}
	if group != ns.infoGroup {
		// the players listed as incompatible were in the other group:
		ns.infoGroup = group
		for i := range ns.info {
			if pi := &ns.info[i]; pi.known && !pi.compatible {
				*pi = netPlayerInfo{}
				g.shouldUpdatePlayersList = true
			}
		}
	}
	if ns.authBlocked && now.Sub(ns.authNotified) >= authNotifyEvery {
		ns.authNotified = now
		g.PushNotification(ns.authMsg)
	}
	if !ns.joinAcked && !ns.authBlocked && now.Sub(ns.joinSent) >= netResend && !now.Before(ns.noGroupUntil) {
		ns.joinSent = now
		var flags uint8
		if spectator {
			flags |= protocol05.JoinSpectator
		} else {
			// told when watched, to send the whole OAM table to the watchers then (see fulloam.go):
			flags |= protocol05.JoinWatchable
		}
		pkt, err := protocol05.MakeJoin(&protocol05.Join{
			JoinSeq:   ns.joinSeq,
			SessionID: ns.sessionID,
			Group:     group,
			Name:      local.NameF,
			Info:      []byte(info),
			Auth:      protocol05.AuthToken(password),
			Flags:     flags,
		})
		if err != nil {
			g.log.Printf("alttp: join: %v\n", err)
			return
		}
		g.sendRaw("join", pkt)
	}
	g.tickSector(now)
	g.tickWatch(now)
	if h := g.spectateHubIfAny(); ns.spectator || (h != nil && (h.HasViews() || h.HasMaps())) {
		g.spectateFetchFacts(now)
	}
	g.tickFacts(now)
}

// netJoinRefused handles the join-nak reasons of group passwords: the join isn't sent again until the group or the
// password changes.
func (g *Game) netJoinRefused(m *protocol05.Message) {
	var msg string
	switch m.Reason {
	case protocol05.NakAuthRequired:
		msg = "this group needs a password"
	case protocol05.NakAuthFailed:
		msg = "wrong group password"
	case protocol05.NakAuthUnexpected:
		msg = "this group exists without a password"
	default:
		return
	}
	g.log.Printf("alttp: server: %s\n", msg)
	// tickNet tells the player, and again every authNotifyEvery while the join stays refused:
	g.net.authMsg, g.net.authNotified = msg, time.Time{}
	g.net.authBlocked = true
}

// localSectors returns the sectors to be in, sorted and without duplicates. A player is in the sector of its location
// (none before a game is loaded and while resetting), and with a server that takes several, in those of the players
// its Spectate views show, in the views' order, up to protocol05.MaxSectors. A spectator is in the sectors of the
// players its views show (see spectate.go). Against a server without set-sectors it is cut to the first.
func (g *Game) localSectors() []uint32 {
	var sectors []uint32
	if g.net.spectator {
		sectors = g.spectatedSectors()
	} else {
		local := g.LocalPlayer()
		if local.Index() < 0 || g.IsResetting() || preGameModule(local.Module) {
			return nil
		}
		own := broadcastSector(local.Location)
		if !g.net.multiSector {
			return []uint32{own}
		}
		// a player watching others in the Spectate views is in their sectors too, after its own, as many as the
		// server takes:
		sectors = []uint32{own}
		for _, s := range g.spectatedSectors() {
			if len(sectors) >= protocol05.MaxSectors {
				break
			}
			if s != own {
				sectors = append(sectors, s)
			}
		}
		slices.Sort(sectors)
		return sectors
	}
	if !g.net.multiSector && len(sectors) > 1 {
		sectors = sectors[:1]
	}
	return sectors
}

// inLocalSector reports whether sector is one of localSectors.
func (g *Game) inLocalSector(sector uint32) bool {
	return slices.Contains(g.localSectors(), sector)
}

// watchedIndexes returns the indexes of the players the Spectate views show, sorted and without duplicates, but the
// local player's: the server tells each of them it's watched, and they send their whole OAM table to their watchers
// (see fulloam.go). Watching oneself, or another local player, is free: the views draw them from their own SNES.
func (g *Game) watchedIndexes() []uint16 {
	var indexes []uint16
	for _, name := range g.spectatedPlayerNames() {
		p := g.spectatedPlayer(name)
		if p == nil || p == g.spectateSelf || p == g.local || p.Index() < 0 || g.peerSelfNamed(name) != nil {
			// the other local players are drawn from what their own games send (see spectate.go's local peers):
			continue
		}
		indexes = append(indexes, uint16(p.Index()))
	}
	slices.Sort(indexes)
	indexes = slices.Compact(indexes)
	if len(indexes) > protocol05.MaxWatching {
		indexes = indexes[:protocol05.MaxWatching]
	}
	return indexes
}

// tickWatch sends the players the views watch when they changed (set-watching), and resends them until acked, to a
// server that supports it.
func (g *Game) tickWatch(now time.Time) {
	ns := &g.net
	if !g.netJoined() || !ns.watchSupported {
		return
	}
	indexes := g.watchedIndexes()
	if !ns.watchedAny && len(indexes) == 0 {
		// nothing to tell the server, which starts with no one watched:
		return
	}
	ns.watchedAny = true
	if !ns.watchSet || !slices.Equal(indexes, ns.watching) {
		ns.watchSeq++
		ns.watchSet, ns.watching = true, indexes
		ns.watchAcked = false
		ns.watchSent = time.Time{}
	}
	if ns.watchAcked || now.Sub(ns.watchSent) < netResend {
		return
	}
	ns.watchSent = now
	g.sendRaw("watch", protocol05.MakeSetWatching(ns.watchSeq, ns.watching))
}

// setWatchers notes how many clients watch the local player, as the server said.
func (g *Game) setWatchers(n int) {
	ns := &g.net
	if n == ns.watchers {
		return
	}
	g.log.Printf("alttp: watched by %d\n", n)
	ns.watchers = n
}

// watchedRemotely reports whether other clients watch the local player.
func (g *Game) watchedRemotely() bool {
	ns := &g.net
	return ns.watchSupported && ns.watchers > 0 && !ns.spectator && g.local.Index() >= 0
}

// tickSector sends the sector set when it changed, and resends it until acked: set-sectors when the server supports
// it, else join-sector or leave-sector.
func (g *Game) tickSector(now time.Time) {
	ns := &g.net
	if !g.netJoined() {
		return
	}
	sectors := g.localSectors()
	if !ns.sectorSet || !slices.Equal(sectors, ns.sectors) {
		ns.sectorSeq++
		ns.sectorSet, ns.sectors = true, sectors
		ns.sectorAcked = false
		ns.sectorSent = time.Time{}
	}
	if ns.sectorAcked || now.Sub(ns.sectorSent) < netResend {
		return
	}
	ns.sectorSent = now
	switch {
	case ns.multiSector:
		g.sendRaw("sector", protocol05.MakeSetSectors(ns.sectorSeq, ns.sectors))
	case len(ns.sectors) > 0:
		g.sendRaw("sector", protocol05.MakeJoinSector(ns.sectorSeq, ns.sectors[0]))
	default:
		g.sendRaw("sector", protocol05.MakeLeaveSector(ns.sectorSeq))
	}
}

// netDisconnected forgets the join and the sector, so that they are sent again on the next connection.
func (g *Game) netDisconnected() {
	ns := &g.net
	ns.joinAcked, ns.joinSent = false, time.Time{}
	ns.sentGroup, ns.sentName, ns.sentInfo = "", "", ""
	ns.authBlocked = false
	ns.sentSpectator, ns.spectator = false, false
	ns.sectorSet, ns.sectorAcked = false, false
	ns.watchSet, ns.watchAcked, ns.watchers = false, false, 0
}

// sendEcho sends an echo to measure the round trip and the server's clock: every 500 ms (slowbeat) for the first
// echoFastSamples after a join, then every 2 s.
func (g *Game) sendEcho() {
	ns := &g.net
	ns.echoTicks++
	if ns.echoes >= echoFastSamples && ns.echoTicks < 4 {
		return
	}
	ns.echoTicks = 0
	g.lastServerSentTime = time.Now()
	g.sendRaw("echo", protocol05.MakeEcho(time.Now().UnixNano()))
}

// sendBroadcast sends a game packet to all players (targets nil), or to those in any of the target sectors: one
// broadcast-sectors when the server supports it and there are several, else one broadcast-sector per sector. segs
// are where the game messages in data start, for the bandwidth counters (see bandwidth.go).
func (g *Game) sendBroadcast(c games.Client, targets []uint32, data []byte, kind string, segs []int) {
	if g.spectating() {
		if targets != nil {
			g.refuse(protocol05.BroadcastSector)
		} else {
			g.refuse(protocol05.BroadcastAll)
		}
		return
	}
	if g.LocalPlayer().Index() < 0 {
		// the server drops broadcasts from clients it hasn't joined:
		return
	}
	var pkts [][]byte
	switch {
	case targets == nil:
		pkts = [][]byte{protocol05.MakeBroadcastAll(data)}
	case len(targets) > 1 && g.net.multiSector:
		pkts = [][]byte{protocol05.MakeBroadcastSectors(targets, data)}
	default:
		for _, t := range targets {
			pkts = append(pkts, protocol05.MakeBroadcastSector(t, data))
		}
	}
	for _, pkt := range pkts {
		g.recordSent(kind, targets != nil, data, segs, len(pkt)+udpIPv4Overhead)
		c.Write() <- pkt
	}
	g.spectateSelfSent(targets, data)
}

// gameBroadcastMessage carries game state broadcast to all other clients in the group, both o2 and alttpo.
type gameBroadcastMessage struct {
	bytes.Buffer

	g *Game
	// segs are where the messages added with add or addBytes start:
	segs []int
}

// gameHeaderSize is the size of the game packet header: the frame number.
const gameHeaderSize = 1

func (m *gameBroadcastMessage) SendToClient(c games.Client) {
	m.g.sendBroadcast(c, nil, m.Bytes(), "all", m.segs)
}

// add writes a game message with f (its type byte, then its body), inserting its length after the type and recording
// where it starts for the bandwidth counters.
func (m *gameBroadcastMessage) add(f func(w io.Writer) error) error {
	start := m.Len()
	if err := f(m); err != nil {
		m.Truncate(start)
		return err
	}
	if m.Len() == start {
		return nil
	}
	msg := append([]byte(nil), m.Bytes()[start:]...)
	if len(msg)-1 > maxMsgLen {
		m.Truncate(start)
		return fmt.Errorf("alttp: message %#02x is %d bytes, more than %d", msg[0], len(msg)-1, maxMsgLen)
	}
	m.Truncate(start)
	m.Write(frameMessage(msg))
	m.segs = append(m.segs, start)
	return nil
}

// addBytes writes a serialized game message (its type byte, then its body), inserting its length after the type and
// recording where it starts for the bandwidth counters.
func (m *gameBroadcastMessage) addBytes(b []byte) {
	if len(b) == 0 {
		return
	}
	_ = m.add(func(w io.Writer) error {
		_, err := w.Write(b)
		return err
	})
}

// empty reports whether no game message was written after the header.
func (m *gameBroadcastMessage) empty() bool {
	return m.Len() <= gameHeaderSize
}

// gameSectorMessage carries game state broadcast only to the clients in some sectors (see broadcastSector): the local
// player's, or the ones it was made for. Both o2 and alttpo read it.
type gameSectorMessage struct {
	gameBroadcastMessage
	// targets are the sectors to send to, sorted and without duplicates; nil for the local player's:
	targets []uint32
}

func (m *gameSectorMessage) SendToClient(c games.Client) {
	m.g.sendBroadcast(c, m.targetSectors(), m.Bytes(), "sector", m.segs)
}

// targetSectors returns the sectors m goes to.
func (m *gameSectorMessage) targetSectors() []uint32 {
	if m.targets != nil {
		return m.targets
	}
	return []uint32{broadcastSector(m.g.LocalPlayer().Location)}
}

func (g *Game) makeBroadcastMessage() (m *gameBroadcastMessage) {
	m = &gameBroadcastMessage{g: g}
	// frame number to correlate separate packets together:
	m.WriteByte(g.lastGameFrame)
	return
}

// makeSectorMessage creates a packet sent only to the clients in the local player's sector (e.g. the same room).
func (g *Game) makeSectorMessage() (m *gameSectorMessage) {
	m = &gameSectorMessage{}
	m.g = g
	m.WriteByte(g.lastGameFrame)
	return
}

// makeSectorMessageTo creates a packet sent to the clients in the sectors of locations, e.g. to the players of a room
// the local player left, or to both rooms of a screen transition.
func (g *Game) makeSectorMessageTo(locations ...uint32) (m *gameSectorMessage) {
	m = g.makeSectorMessage()
	m.targets = make([]uint32, 0, len(locations))
	for _, l := range locations {
		m.targets = append(m.targets, broadcastSector(l))
	}
	slices.Sort(m.targets)
	m.targets = slices.Compact(m.targets)
	return
}

func (g *Game) send(m gameMessage) {
	c := g.client
	if c == nil || !c.IsConnected() || g.local.Index() < 0 && !g.spectating() {
		// not in a group, so nothing goes out; a view of the local player sees it as if it had:
		switch m := m.(type) {
		case *gameBroadcastMessage:
			g.spectateSelfSent(nil, m.Bytes())
		case *gameSectorMessage:
			g.spectateSelfSent(m.targetSectors(), m.Bytes())
		}
		return
	}
	if g.spectating() {
		// counted by sendBroadcast:
		m.SendToClient(c)
		return
	}

	if g.batch != nil && g.batch.add(g, m) {
		return
	}
	m.SendToClient(c)
}

// maxGamePacket is the most game data merged into one packet; MaxPacketSize less the p5 envelope, with room to spare:
const maxGamePacket = 1400

// frameBatch merges the messages a frame sends to all players, and to each set of sectors, into as few packets as fit
// maxGamePacket.
type frameBatch struct {
	all *gameBroadcastMessage
	// the sector messages by target set, in the order the sets first came:
	sectors []*gameSectorMessage
}

// add merges m into the batch, sending the batch's packet first if m doesn't fit; false if m can't be merged.
func (b *frameBatch) add(g *Game, m gameMessage) bool {
	switch m := m.(type) {
	case *gameBroadcastMessage:
		if m.Len() > maxGamePacket {
			return false
		}
		if b.all != nil && b.all.Len()+m.Len()-gameHeaderSize > maxGamePacket {
			b.all.SendToClient(g.client)
			b.all = nil
		}
		if b.all == nil {
			b.all = g.makeBroadcastMessage()
		}
		b.all.merge(m)
		return true
	case *gameSectorMessage:
		if m.Len() > maxGamePacket {
			return false
		}
		targets := m.targetSectors()
		i := slices.IndexFunc(b.sectors, func(o *gameSectorMessage) bool { return slices.Equal(o.targets, targets) })
		if i >= 0 && b.sectors[i].Len()+m.Len()-gameHeaderSize > maxGamePacket {
			b.sectors[i].SendToClient(g.client)
			b.sectors = slices.Delete(b.sectors, i, i+1)
			i = -1
		}
		if i < 0 {
			o := g.makeSectorMessage()
			o.targets = targets
			b.sectors = append(b.sectors, o)
			i = len(b.sectors) - 1
		}
		b.sectors[i].merge(&m.gameBroadcastMessage)
		return true
	}
	return false
}

// flushBatch sends the frame's packets and ends the batch.
func (g *Game) flushBatch() {
	b := g.batch
	g.batch = nil
	if b == nil || g.client == nil || !g.client.IsConnected() || g.spectating() {
		return
	}
	if b.all != nil && !b.all.empty() {
		b.all.SendToClient(g.client)
	}
	for _, m := range b.sectors {
		if !m.empty() {
			m.SendToClient(g.client)
		}
	}
}

// merge appends the messages of o (without its header) to m.
func (m *gameBroadcastMessage) merge(o *gameBroadcastMessage) {
	base := m.Len() - gameHeaderSize
	for _, s := range o.segs {
		m.segs = append(m.segs, s+base)
	}
	m.Write(o.Bytes()[gameHeaderSize:])
}

// assignLocalIndex moves the local player to the index the server gave it.
func (g *Game) assignLocalIndex(index int) {
	p := &g.players[index]
	if g.local.Index() == index && g.local == p {
		return
	}
	if p != g.local {
		// copy local player data into players array at the appropriate index:
		g.players[index] = *g.local
		// clear out old Player:
		g.local.IndexF = -1
		g.local.Ttl = 0
		// the run moved with the local player; don't count it twice:
		g.local.GameStartTime, g.local.GameFinishTime = time.Time{}, time.Time{}
		g.local.RunTiming = runTimingRemote{}
	}
	// repoint local into the array:
	g.local = p
	g.activePlayersClean = false
	p.IndexF = index
	// listed under its index: after losing the server, the SNES read that made it active again came while it had none,
	// so that list update left it out:
	g.shouldUpdatePlayersList = true
}

func (g *Game) handleNetMessage(msg []byte) (err error) {
	// never let a malformed packet from another client take down the game loop:
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("alttp: net: %v", rec)
			g.log.Println(err)
		}
	}()

	m, err := protocol05.Decode(msg)
	if err != nil {
		// other protocols and malformed packets are ignored:
		return nil
	}
	now := time.Now()
	ns := &g.net

	switch m.Kind {
	case protocol05.JoinAck:
		if m.JoinSeq != ns.joinSeq {
			return
		}
		ns.multiSector = m.AckFlags&protocol05.AckMultiSector != 0
		ns.watchSupported = m.AckFlags&protocol05.AckWatch != 0
		ns.noGroupUntil = time.Time{}
		if ns.sentSpectator {
			if m.AckFlags&protocol05.AckSpectator == 0 {
				// an older server made us a player the others can see; leave at once:
				g.sendRaw("leave", protocol05.MakeLeave())
				g.log.Println("alttp: server: no spectator support")
				ns.authMsg, ns.authNotified = "this server doesn't support spectators", time.Time{}
				ns.authBlocked, ns.joinAcked = true, false
				return
			}
			wasJoined := ns.joinAcked && ns.spectator
			ns.joinAcked, ns.spectator = true, true
			g.lastServerTime, g.lastServerRecvTime = m.ServerTime, now
			if !wasJoined {
				ns.echoes = 0
				ns.sectorSet, ns.sectorAcked = false, false
				ns.watchSet, ns.watchAcked, ns.watchers = false, false, 0
				g.factsJoined()
				// we were a player until now:
				g.detachLocal()
			}
			g.noteServerBack()
			g.tickSector(now)
			return
		}
		if int(m.PlayerIndex) >= MaxPlayers {
			g.log.Printf("alttp: server gave us index %d; this o2 version holds %d players\n", m.PlayerIndex, MaxPlayers)
			g.PushNotification(fmt.Sprintf("group too large for this o2 version (index %d)", m.PlayerIndex))
			return
		}
		wasJoined := g.local.Index() >= 0 && ns.joinAcked && !ns.spectator
		ns.joinAcked, ns.spectator = true, false
		g.lastServerTime, g.lastServerRecvTime = m.ServerTime, now
		if !wasJoined {
			ns.echoes = 0
			ns.sectorSet, ns.sectorAcked = false, false
			ns.watchSet, ns.watchAcked, ns.watchers = false, false, 0
			g.factsJoined()
		}
		g.assignLocalIndex(int(m.PlayerIndex))
		// back in the group after losing the server:
		g.noteServerBack()
		g.tickSector(now)
	case protocol05.JoinNak:
		if m.Reason == protocol05.NakNoGroup {
			// a spectator can't create the group; try again in a while:
			if ns.noGroupUntil.IsZero() {
				g.log.Println("alttp: server: group has no players yet")
				g.PushNotification("group has no players yet")
			}
			ns.noGroupUntil = now.Add(spectatorNoGroupRetry)
			return
		}
		if m.Reason >= protocol05.NakAuthRequired {
			g.netJoinRefused(&m)
			return
		}
		if m.Reason == protocol05.NakGroupFull {
			g.log.Println("alttp: server: group full")
		}
		if ns.joinAcked {
			// the server lost us (it restarted, or we were away too long); join again:
			g.log.Println("alttp: server: not in a group; joining again")
			g.noteServerLost(true)
			ns.joinAcked, ns.joinSent = false, time.Time{}
		}
	case protocol05.SectorAck:
		if m.SectorSeq == ns.sectorSeq {
			ns.sectorAcked = true
		}
	case protocol05.EchoReply:
		ns.echoes++
		g.lastServerTime, g.lastServerRecvTime = m.ServerTime, now
		g.clock.echo(m.ClientTime, m.ServerTime.UnixNano(), now)
		if m.HasWatchers {
			g.setWatchers(int(m.Watchers))
		}
	case protocol05.WatchAck:
		if m.WatchSeq == ns.watchSeq {
			ns.watchAcked = true
		}
	case protocol05.Watched:
		g.setWatchers(int(m.Watchers))
	case protocol05.PlayerInfo:
		for _, e := range m.Players {
			g.playerInfo(e, now)
		}
	case protocol05.PlayerLeft:
		g.playerLeft(int(m.PlayerIndex), now)
	case protocol05.FactStatus:
		g.factStatus(&m)
	case protocol05.FactList:
		g.factList(&m)
	case protocol05.FactData:
		g.factChunk(&m)
	case protocol05.RelayAll, protocol05.RelaySector:
		index := int(m.PlayerIndex)
		if index >= MaxPlayers || index == g.local.Index() || now.Before(ns.graceUntil[index]) {
			return
		}
		if m.Kind == protocol05.RelaySector {
			// the server routed it by the sectors it last heard us join; drop it if we moved since:
			if !g.inLocalSector(m.Sector) {
				return
			}
		}
		pi := &ns.info[index]
		if !pi.known {
			g.whoIs(index, now)
			return
		}
		if !pi.compatible {
			return
		}
		p := &g.players[index]
		p.IndexF = index
		g.applyPlayerInfo(p, pi)
		stamp := protocol05.ExpandServerTime(m.ServerTimeMs, g.ServerNow())
		p.lastServerStamp = stamp
		g.lastServerTime, g.lastServerRecvTime = stamp, now
		if err = g.Deserialize(bytes.NewReader(m.Data), p); err != nil {
			g.log.Printf("alttp: net: deserialize: %v\n", err)
		}
		p.spectateChanged = now
		// reset player Ttl:
		g.SetTTL(p, 255)
		g.announceJoined(p)
	}

	if g.shouldUpdatePlayersList {
		g.updatePlayersList()
	}
	switch m.Kind {
	case protocol05.RelayAll, protocol05.RelaySector, protocol05.PlayerInfo, protocol05.PlayerLeft, protocol05.SectorAck,
		protocol05.FactData:
		g.spectatePublish(now)
	}

	return
}

// whoIs asks the server for a player's player-info, at most every whoIsResend.
func (g *Game) whoIs(index int, now time.Time) {
	ns := &g.net
	if now.Sub(ns.whoIsSent[index]) < whoIsResend {
		return
	}
	ns.whoIsSent[index] = now
	g.sendRaw("who-is", protocol05.MakeWhoIs([]uint16{uint16(index)}))
}

// playerInfo records a player's name, team and game protocol version.
func (g *Game) playerInfo(e protocol05.PlayerInfoEntry, now time.Time) {
	index := int(e.PlayerIndex)
	if index >= MaxPlayers || index == g.local.Index() {
		return
	}
	ns := &g.net
	// a player-info during the grace period is the same player coming back:
	ns.graceUntil[index] = time.Time{}

	pi := &ns.info[index]
	compatible := len(e.Info) >= 1 && e.Info[0] == SerializationVersion
	if compatible != pi.compatible && !compatible {
		g.log.Printf("alttp: player[%02x]: %s runs an incompatible version\n", uint8(index), e.Name)
		g.PushNotification(fmt.Sprintf("%s runs an incompatible version", e.Name))
	}
	if !compatible && (!pi.known || pi.compatible || pi.name != e.Name) {
		// listed as incompatible:
		g.shouldUpdatePlayersList = true
	}
	pi.known, pi.compatible, pi.name = true, compatible, e.Name
	if len(e.Info) >= 2 {
		pi.team = e.Info[1]
	}

	p := &g.players[index]
	p.IndexF = index
	g.applyPlayerInfo(p, pi)
	if compatible {
		g.SetTTL(p, 255)
		g.announceJoined(p)
	}
}

// applyPlayerInfo sets a player's name and team from its player-info.
func (g *Game) applyPlayerInfo(p *Player, pi *netPlayerInfo) {
	if p.NameF != pi.name {
		p.NameF = pi.name
		p.showJoinMessage = true
		g.shouldUpdatePlayersList = true
	}
	if p.Team != pi.team {
		p.Team = pi.team
		g.shouldUpdatePlayersList = true
	}
}

// announceJoined announces a player once its name is known.
func (g *Game) announceJoined(p *Player) {
	if p.showJoinMessage && p.Name() != "" && p.Ttl > 0 {
		g.log.Printf("alttp: player[%02x]: %s joined\n", uint8(p.Index()), p.Name())
		g.PushNotification(fmt.Sprintf("%s joined", p.Name()))
		p.showJoinMessage = false
		g.activePlayersClean = false
		g.shouldUpdatePlayersList = true
	}
}

// playerLeft clears a player that left the group and reserves its slot for the grace period.
func (g *Game) playerLeft(index int, now time.Time) {
	if index >= MaxPlayers || index == g.local.Index() {
		return
	}
	g.net.graceUntil[index] = now.Add(playerGrace)
	if pi := &g.net.info[index]; pi.known && !pi.compatible {
		// listed as incompatible:
		g.shouldUpdatePlayersList = true
	}
	g.net.info[index] = netPlayerInfo{}
	// (the Spectate page lists the players the server does):
	g.shouldUpdatePlayersList = true
	g.factsPlayerLeft(index)
	p := &g.players[index]
	if p.Ttl > 0 {
		g.PlayerLeft(p)
	}
}
