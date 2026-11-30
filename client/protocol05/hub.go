package protocol05

import (
	"crypto/sha256"
	"time"
)

// Hub is an in-memory protocol 0x05 server for tests. It routes packets between connections the way o2-server does,
// for one group, without timeouts, grace periods or quotas. Connections are numbered by the test; a connection's
// player index is the order it first joined in. Spectators, sector sets and broadcast-sectors work as in o2-server's
// p5spectator.go, and watching as in its p5watch.go.
type Hub struct {
	Now func() time.Time
	// Legacy makes the hub act as a server from before spectators and sector sets: its join-ack has no flags, a
	// spectator join is a player join, and set-sectors, broadcast-sectors, set-watching and broadcast-watchers are
	// dropped.
	Legacy bool
	// NoWatch makes the hub act as a server from before watching: no AckWatch, and set-watching and
	// broadcast-watchers are dropped.
	NoWatch bool

	byConn     map[int]int
	players    []hubPlayer
	spectators map[int]*hubSectors

	// the group's password token, set by the first join with one; created is true once anyone joined:
	created bool
	token   []byte

	// watching is the players each connection watches (set-watching), watchable the players' connections that
	// joined with JoinWatchable, and watchersSent the watcher count last sent to each player index:
	watching     map[int]*hubWatch
	watchable    map[int]bool
	watchersSent map[int]uint16
}

// hubWatch is the players a client watches:
type hubWatch struct {
	indexes []uint16
	seq     uint8
	seqSet  bool
}

type hubPlayer struct {
	conn      int
	live      bool
	sessionID uint64
	name      string
	info      []byte
	hubSectors
	facts map[uint8]*hubFact
}

// hubSectors is a client's sector set:
type hubSectors struct {
	sessionID uint64
	sectors   []uint32
	sectorSeq uint8
	seqSet    bool
}

func (s *hubSectors) has(sector uint32) bool {
	for _, x := range s.sectors {
		if x == sector {
			return true
		}
	}
	return false
}

func (s *hubSectors) apply(seq uint8, sectors []uint32) {
	if s.seqSet && int8(seq-s.sectorSeq) <= 0 {
		return
	}
	s.sectorSeq, s.seqSet = seq, true
	s.sectors = s.sectors[:0]
	for _, x := range sectors {
		if !s.has(x) {
			s.sectors = append(s.sectors, x)
		}
	}
}

type hubFact struct {
	size     int
	received uint64
	data     []byte
	complete bool
	hash     Hash
}

// Delivery is a packet the hub sends to a connection.
type Delivery struct {
	To  int
	Pkt []byte
}

func NewHub(now func() time.Time) *Hub {
	return &Hub{Now: now, byConn: make(map[int]int), spectators: make(map[int]*hubSectors),
		watching: make(map[int]*hubWatch), watchable: make(map[int]bool), watchersSent: make(map[int]uint16)}
}

// IsSpectator reports whether a connection is joined as a spectator.
func (h *Hub) IsSpectator(conn int) bool { return h.spectators[conn] != nil }

// Sectors returns the sectors a connection (a player or a spectator) is in.
func (h *Hub) Sectors(conn int) []uint32 {
	if sp := h.spectators[conn]; sp != nil {
		return append([]uint32(nil), sp.sectors...)
	}
	if i := h.PlayerIndex(conn); i >= 0 {
		return append([]uint32(nil), h.players[i].sectors...)
	}
	return nil
}

// PlayerIndex returns the player index of a connection, or -1.
func (h *Hub) PlayerIndex(conn int) int {
	if i, ok := h.byConn[conn]; ok && h.players[i].live {
		return i
	}
	return -1
}

// Watchers returns how many connections watch player index idx.
func (h *Hub) Watchers(idx int) int {
	n := 0
	for c, w := range h.watching {
		if h.PlayerIndex(c) == idx {
			continue
		}
		for _, i := range w.indexes {
			if int(i) == idx {
				n++
				break
			}
		}
	}
	return n
}

// setWatching applies a set-watching from conn.
func (h *Hub) setWatching(conn int, seq uint8, indexes []uint16) {
	w := h.watching[conn]
	if w == nil {
		w = &hubWatch{}
		h.watching[conn] = w
	}
	if w.seqSet && int8(seq-w.seq) <= 0 {
		return
	}
	w.seq, w.seqSet = seq, true
	w.indexes = w.indexes[:0]
	for _, i := range indexes {
		if !slicesContains(w.indexes, i) {
			w.indexes = append(w.indexes, i)
		}
	}
}

func slicesContains(s []uint16, v uint16) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// notifyWatched tells each watchable player whose watcher count changed the new count.
func (h *Hub) notifyWatched() (out []Delivery) {
	for i := range h.players {
		p := &h.players[i]
		if !p.live || !h.watchable[p.conn] {
			continue
		}
		n := uint16(h.Watchers(i))
		if n != h.watchersSent[i] {
			h.watchersSent[i] = n
			out = append(out, Delivery{p.conn, MakeWatched(n)})
		}
	}
	return
}

// Sector returns the sector a connection's player is in.
func (h *Hub) Sector(conn int) (sector uint32, ok bool) {
	i := h.PlayerIndex(conn)
	if i < 0 {
		return 0, false
	}
	if len(h.players[i].sectors) == 0 {
		return 0, false
	}
	return h.players[i].sectors[0], true
}

// Handle processes a packet from a connection and returns what the hub sends in reply.
func (h *Hub) Handle(conn int, pkt []byte) (out []Delivery) {
	q, err := DecodeRequest(pkt)
	if err != nil {
		return nil
	}
	send := func(to int, b []byte) { out = append(out, Delivery{To: to, Pkt: b}) }
	others := func(except int, b []byte) {
		for i := range h.players {
			if p := &h.players[i]; p.live && i != except {
				send(p.conn, b)
			}
		}
		for c := range h.spectators {
			send(c, b)
		}
	}
	ackFlags := []uint8{AckMultiSector | AckWatch}
	spectatorFlags := uint8(AckSpectator | AckMultiSector | AckWatch)
	if h.NoWatch {
		ackFlags, spectatorFlags = []uint8{AckMultiSector}, AckSpectator|AckMultiSector
		if q.Kind == SetWatching || q.Kind == BroadcastWatchers {
			return nil
		}
	}
	if h.Legacy {
		ackFlags = nil
		if q.Kind == SetSectors || q.Kind == BroadcastSectors || q.Kind == SetWatching || q.Kind == BroadcastWatchers {
			return nil
		}
	}

	if q.Kind == JoinGroup && q.Join.Flags&JoinSpectator != 0 && !h.Legacy {
		if sp := h.spectators[conn]; sp != nil && sp.sessionID == q.Join.SessionID {
			send(conn, MakeJoinAck(q.Join.JoinSeq, SpectatorIndex, h.Now(), spectatorFlags))
			return
		}
		live := false
		for i := range h.players {
			live = live || h.players[i].live
		}
		a := q.Join.Auth
		switch {
		case !h.created || !live:
			send(conn, MakeJoinNak(NakNoGroup))
			return
		case h.token == nil && len(a) != 0:
			send(conn, MakeJoinNak(NakAuthUnexpected))
			return
		case h.token != nil && len(a) == 0:
			send(conn, MakeJoinNak(NakAuthRequired))
			return
		case h.token != nil && string(a) != string(h.token):
			send(conn, MakeJoinNak(NakAuthFailed))
			return
		case len(h.spectators) >= MaxSpectators:
			send(conn, MakeJoinNak(NakGroupFull))
			return
		}
		if idx, ok := h.byConn[conn]; ok && h.players[idx].live {
			// a player becoming a spectator leaves first:
			out = append(out, h.leave(conn, idx, LeftMoved, others)...)
		}
		h.spectators[conn] = &hubSectors{sessionID: q.Join.SessionID}
		delete(h.watching, conn)
		send(conn, MakeJoinAck(q.Join.JoinSeq, SpectatorIndex, h.Now(), spectatorFlags))
		out = append(out, h.roster(conn, nil)...)
		return append(out, h.notifyWatched()...)
	}

	if sp := h.spectators[conn]; sp != nil {
		switch q.Kind {
		case JoinGroup:
			// a spectator becoming a player:
			delete(h.spectators, conn)
			delete(h.watching, conn)
		case LeaveGroup:
			delete(h.spectators, conn)
			delete(h.watching, conn)
			return h.notifyWatched()
		case JoinSector, LeaveSector, SetSectors:
			if len(q.Sectors) <= MaxSectors {
				sp.apply(q.SectorSeq, q.Sectors)
				send(conn, MakeSectorAck(q.SectorSeq))
			}
			return
		case Echo:
			send(conn, MakeEchoReply(q.ClientTime, h.Now()))
			return
		case SetWatching:
			if len(q.Indexes) <= MaxWatching {
				h.setWatching(conn, q.WatchSeq, q.Indexes)
				send(conn, MakeWatchAck(q.WatchSeq))
				out = append(out, h.notifyWatched()...)
			}
			return
		case WhoIs:
			return append(out, h.roster(conn, q.Indexes)...)
		case FactGet:
			return append(out, h.factGet(conn, q.Gets)...)
		case FactPut:
			send(conn, MakeFactStatus(q.FactNum, FactRejected, 0))
			return
		default:
			// broadcasts are dropped:
			return nil
		}
	}

	if q.Kind == JoinGroup {
		idx, ok := h.byConn[conn]
		if !ok || !h.players[idx].live {
			// group passwords, as in o2-server's p5auth.go:
			a := q.Join.Auth
			switch {
			case len(a) != 0 && len(a) != sha256.Size, h.created && h.token == nil && len(a) != 0:
				send(conn, MakeJoinNak(NakAuthUnexpected))
				return
			case h.created && h.token != nil && len(a) == 0:
				send(conn, MakeJoinNak(NakAuthRequired))
				return
			case h.created && h.token != nil && string(a) != string(h.token):
				send(conn, MakeJoinNak(NakAuthFailed))
				return
			case !h.created:
				h.token = append([]byte(nil), a...)
				if len(a) == 0 {
					h.token = nil
				}
			}
			h.created = true
		}
		fresh := !ok || !h.players[idx].live
		if !ok {
			// a session that left keeps its index:
			idx = -1
			for i := range h.players {
				if !h.players[i].live && h.players[i].sessionID == q.Join.SessionID {
					idx = i
					break
				}
			}
			if idx < 0 {
				h.players = append(h.players, hubPlayer{facts: make(map[uint8]*hubFact)})
				idx = len(h.players) - 1
			}
			h.byConn[conn] = idx
		}
		p := &h.players[idx]
		changed := p.name != q.Join.Name || string(p.info) != string(q.Join.Info)
		p.conn, p.live, p.sessionID = conn, true, q.Join.SessionID
		if !h.NoWatch && !h.Legacy {
			h.watchable[conn] = q.Join.Flags&JoinWatchable != 0
		}
		p.name, p.info = q.Join.Name, append([]byte(nil), q.Join.Info...)
		send(conn, MakeJoinAck(q.Join.JoinSeq, uint16(idx), h.Now(), ackFlags...))
		if fresh || changed {
			others(idx, MakePlayerInfo([]PlayerInfoEntry{{uint16(idx), p.name, p.info}}))
		}
		if fresh {
			if fl := h.factList(idx); fl != nil {
				others(idx, fl)
			}
			out = append(out, h.roster(conn, nil)...)
			h.watchersSent[idx] = 0
			out = append(out, h.notifyWatched()...)
		}
		return
	}

	idx, ok := h.byConn[conn]
	if !ok || !h.players[idx].live {
		if q.Kind != LeaveGroup {
			send(conn, MakeJoinNak(NakNotJoined))
		}
		return
	}
	p := &h.players[idx]

	switch q.Kind {
	case LeaveGroup:
		out = append(out, h.leave(conn, idx, LeftLeft, others)...)
	case JoinSector, LeaveSector, SetSectors:
		if len(q.Sectors) > MaxSectors {
			return
		}
		p.apply(q.SectorSeq, q.Sectors)
		send(conn, MakeSectorAck(q.SectorSeq))
	case Echo:
		if h.watchable[conn] {
			send(conn, MakeEchoReply(q.ClientTime, h.Now(), uint16(h.Watchers(idx))))
		} else {
			send(conn, MakeEchoReply(q.ClientTime, h.Now()))
		}
	case SetWatching:
		if len(q.Indexes) > MaxWatching {
			return
		}
		h.setWatching(conn, q.WatchSeq, q.Indexes)
		send(conn, MakeWatchAck(q.WatchSeq))
		out = append(out, h.notifyWatched()...)
	case BroadcastWatchers:
		relay := MakeRelay(uint16(idx), h.Now(), false, 0, q.Data)
		for c, w := range h.watching {
			if c != conn && slicesContains(w.indexes, uint16(idx)) {
				send(c, relay)
			}
		}
	case WhoIs:
		out = append(out, h.roster(conn, q.Indexes)...)
	case FactPut:
		f := p.facts[q.FactNum]
		if f != nil && f.complete {
			send(conn, MakeFactStatus(q.FactNum, FactComplete, f.received))
			return
		}
		if q.FactSize < 1 || q.FactSize > MaxFactSize || q.Chunk >= ChunkCount(q.FactSize) ||
			len(q.Data) != ChunkLen(q.FactSize, q.Chunk) || (f != nil && f.size != q.FactSize) {
			send(conn, MakeFactStatus(q.FactNum, FactRejected, 0))
			return
		}
		if f == nil {
			f = &hubFact{size: q.FactSize, data: make([]byte, q.FactSize)}
			p.facts[q.FactNum] = f
		}
		copy(f.data[q.Chunk*FactChunkSize:], q.Data)
		f.received |= 1 << q.Chunk
		if f.received != AllChunks(f.size) {
			send(conn, MakeFactStatus(q.FactNum, FactReceiving, f.received))
			return
		}
		sum := sha256.Sum256(f.data)
		copy(f.hash[:], sum[:])
		f.complete = true
		send(conn, MakeFactStatus(q.FactNum, FactComplete, f.received))
		others(-1, MakeFactList(uint16(idx), []FactEntry{{q.FactNum, f.size, f.hash}}))
	case FactGet:
		out = append(out, h.factGet(conn, q.Gets)...)
	case BroadcastAll:
		relay := MakeRelay(uint16(idx), h.Now(), false, 0, q.Data)
		others(idx, relay)
	case BroadcastSector, BroadcastSectors:
		if len(q.Sectors) < 1 || len(q.Sectors) > MaxSectors {
			return
		}
		// one relay-sector per recipient, carrying the first listed sector it's in:
		to := func(c int, s *hubSectors) {
			for _, t := range q.Sectors {
				if s.has(t) {
					send(c, MakeRelay(uint16(idx), h.Now(), true, t, q.Data))
					return
				}
			}
		}
		for i := range h.players {
			if o := &h.players[i]; o.live && i != idx {
				to(o.conn, &o.hubSectors)
			}
		}
		for c, sp := range h.spectators {
			to(c, sp)
		}
	}
	return
}

// leave takes the player at idx out, and returns the watched notices of the players it watched.
func (h *Hub) leave(conn, idx int, reason uint8, others func(int, []byte)) []Delivery {
	p := &h.players[idx]
	p.live, p.sectors, p.seqSet = false, nil, false
	delete(h.byConn, conn)
	delete(h.watching, conn)
	delete(h.watchable, conn)
	delete(h.watchersSent, idx)
	others(-1, MakePlayerLeft(uint16(idx), reason))
	return h.notifyWatched()
}

func (h *Hub) factGet(conn int, gets []FactRequest) (out []Delivery) {
	for _, g := range gets {
		if int(g.PlayerIndex) >= len(h.players) || !h.players[g.PlayerIndex].live {
			continue
		}
		f := h.players[g.PlayerIndex].facts[g.FactNum]
		if f == nil || !f.complete {
			continue
		}
		for i := 0; i < ChunkCount(f.size); i++ {
			if g.Chunks&(1<<i) != 0 {
				o := i * FactChunkSize
				out = append(out, Delivery{conn, MakeFactData(g.PlayerIndex, g.FactNum, i, f.data[o:o+ChunkLen(f.size, i)])})
			}
		}
	}
	return
}

func (h *Hub) factList(idx int) []byte {
	var es []FactEntry
	for n := 0; n < 256; n++ {
		if f := h.players[idx].facts[uint8(n)]; f != nil && f.complete {
			es = append(es, FactEntry{uint8(n), f.size, f.hash})
		}
	}
	if es == nil {
		return nil
	}
	return MakeFactList(uint16(idx), es)
}

// roster returns player-info and fact-lists of the requested (nil = all live) players for conn.
func (h *Hub) roster(conn int, indexes []uint16) (out []Delivery) {
	if indexes == nil {
		for i := range h.players {
			if h.players[i].live {
				indexes = append(indexes, uint16(i))
			}
		}
	}
	var es []PlayerInfoEntry
	var lists [][]byte
	for _, i := range indexes {
		if int(i) >= len(h.players) || !h.players[i].live {
			continue
		}
		es = append(es, PlayerInfoEntry{i, h.players[i].name, h.players[i].info})
		if fl := h.factList(int(i)); fl != nil {
			lists = append(lists, fl)
		}
	}
	if es != nil {
		out = append(out, Delivery{conn, MakePlayerInfo(es)})
	}
	for _, l := range lists {
		out = append(out, Delivery{conn, l})
	}
	return
}
