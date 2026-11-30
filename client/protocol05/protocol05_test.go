package protocol05

import (
	"bytes"
	"testing"
	"time"
)

func TestJoinRoundTrip(t *testing.T) {
	j := Join{JoinSeq: 3, SessionID: 0xAABBCCDD11223344, Group: "group", Name: "name", Info: []byte{2, 1}}
	b, err := MakeJoin(&j)
	if err != nil {
		t.Fatal(err)
	}
	q, err := DecodeRequest(b)
	if err != nil || q.Kind != JoinGroup || q.Join.JoinSeq != 3 || q.Join.SessionID != j.SessionID ||
		q.Join.Group != "group" || q.Join.Name != "name" || !bytes.Equal(q.Join.Info, j.Info) {
		t.Fatalf("%+v %v", q, err)
	}
	if _, err := DecodeRequest(b[:len(b)-1]); err == nil {
		t.Fatal("truncated join decoded")
	}
}

func TestServerMessages(t *testing.T) {
	now := time.Unix(1700000000, 123000000)
	m, err := Decode(MakeJoinAck(5, 300, now))
	if err != nil || m.JoinSeq != 5 || m.PlayerIndex != 300 || !m.ServerTime.Equal(now) {
		t.Fatalf("join-ack %+v %v", m, err)
	}
	m, err = Decode(MakePlayerInfo([]PlayerInfoEntry{{1, "a", []byte{2}}, {7, "bob", nil}}))
	if err != nil || len(m.Players) != 2 || m.Players[1].PlayerIndex != 7 || m.Players[1].Name != "bob" {
		t.Fatalf("player-info %+v %v", m, err)
	}
	m, err = Decode(MakeFactList(2, []FactEntry{{0, 38528, Hash{1, 2}}}))
	if err != nil || m.PlayerIndex != 2 || len(m.Facts) != 1 || m.Facts[0].Size != 38528 || m.Facts[0].Hash[1] != 2 {
		t.Fatalf("fact-list %+v %v", m, err)
	}
	m, err = Decode(MakeRelay(4, now, true, 0x1234, []byte{9, 8}))
	if err != nil || m.Kind != RelaySector || m.PlayerIndex != 4 || m.Sector != 0x1234 ||
		m.ServerTimeMs != uint16(now.UnixMilli()) || !bytes.Equal(m.Data, []byte{9, 8}) {
		t.Fatalf("relay %+v %v", m, err)
	}
}

func TestExpandServerTime(t *testing.T) {
	now := time.UnixMilli(0x12345678_9ABC)
	for _, d := range []time.Duration{0, -time.Second, -30 * time.Second, 900 * time.Millisecond} {
		at := now.Add(d)
		got := ExpandServerTime(uint16(at.UnixMilli()), now)
		if !got.Equal(time.UnixMilli(at.UnixMilli())) {
			t.Fatalf("%v: got %v want %v", d, got, at)
		}
	}
}

func TestChunks(t *testing.T) {
	if ChunkCount(1) != 1 || ChunkCount(1024) != 1 || ChunkCount(1025) != 2 || ChunkCount(MaxFactSize) != 64 {
		t.Fatal("ChunkCount")
	}
	if AllChunks(MaxFactSize) != ^uint64(0) || AllChunks(2500) != 7 || ChunkLen(2500, 2) != 452 {
		t.Fatal("AllChunks/ChunkLen")
	}
}

func TestHubFacts(t *testing.T) {
	now := time.Unix(1, 0)
	h := NewHub(func() time.Time { return now })
	join := func(conn int, session uint64) {
		b, _ := MakeJoin(&Join{JoinSeq: 1, SessionID: session, Group: "g", Name: "p"})
		h.Handle(conn, b)
	}
	join(10, 1)
	join(20, 2)
	fact := bytes.Repeat([]byte{7}, 1500)
	h.Handle(10, MakeFactPut(0, 1500, 0, fact[:1024]))
	out := h.Handle(10, MakeFactPut(0, 1500, 1, fact[1024:]))
	var list Message
	for _, d := range out {
		if m, _ := Decode(d.Pkt); m.Kind == FactList && d.To == 20 {
			list = m
		}
	}
	if len(list.Facts) != 1 || list.Facts[0].Size != 1500 {
		t.Fatalf("fact-list %+v", list)
	}
	out = h.Handle(20, MakeFactGet([]FactRequest{{0, 0, 3}}))
	if len(out) != 2 {
		t.Fatalf("fact-data %d", len(out))
	}
	m, _ := Decode(out[1].Pkt)
	if m.Chunk != 1 || !bytes.Equal(m.Data, fact[1024:]) {
		t.Fatalf("chunk %+v", m)
	}
}

func TestSpectatorEncoding(t *testing.T) {
	b, _ := MakeJoin(&Join{JoinSeq: 1, Group: "g", Flags: JoinSpectator})
	q, err := DecodeRequest(b)
	if err != nil || q.Join.Flags != JoinSpectator || len(q.Join.Auth) != 0 {
		t.Fatalf("join %+v %v", q, err)
	}
	m, err := Decode(MakeJoinAck(1, SpectatorIndex, time.Unix(1, 0), AckSpectator|AckMultiSector))
	if err != nil || m.AckFlags != AckSpectator|AckMultiSector || m.PlayerIndex != SpectatorIndex {
		t.Fatalf("ack %+v %v", m, err)
	}
	q, err = DecodeRequest(MakeSetSectors(4, []uint32{1, 2}))
	if err != nil || q.SectorSeq != 4 || len(q.Sectors) != 2 || q.Sectors[1] != 2 {
		t.Fatalf("set-sectors %+v %v", q, err)
	}
	q, err = DecodeRequest(MakeBroadcastSectors([]uint32{5, 6}, []byte{9}))
	if err != nil || len(q.Sectors) != 2 || q.Sectors[0] != 5 || !bytes.Equal(q.Data, []byte{9}) {
		t.Fatalf("broadcast-sectors %+v %v", q, err)
	}
}

func TestHubSpectator(t *testing.T) {
	h := NewHub(func() time.Time { return time.Unix(1, 0) })
	join := func(conn int, session uint64, flags uint8) []Delivery {
		b, _ := MakeJoin(&Join{JoinSeq: 1, SessionID: session, Group: "g", Name: "p", Flags: flags})
		return h.Handle(conn, b)
	}
	if out := join(9, 9, JoinSpectator); len(out) != 1 {
		t.Fatalf("no-group %d", len(out))
	} else if m, _ := Decode(out[0].Pkt); m.Kind != JoinNak || m.Reason != NakNoGroup {
		t.Fatalf("no-group %+v", m)
	}
	join(1, 1, 0)
	join(2, 2, 0)
	out := join(9, 9, JoinSpectator)
	if m, _ := Decode(out[0].Pkt); m.Kind != JoinAck || m.AckFlags != AckSpectator|AckMultiSector|AckWatch {
		t.Fatalf("spectator ack %+v", m)
	}
	for _, d := range out {
		if d.To != 9 {
			t.Fatalf("spectator join told %d", d.To)
		}
	}
	h.Handle(1, MakeJoinSector(1, 10))
	h.Handle(2, MakeSetSectors(1, []uint32{20, 30}))
	h.Handle(9, MakeSetSectors(1, []uint32{10, 20}))
	if s := h.Sectors(9); len(s) != 2 {
		t.Fatalf("spectator sectors %v", s)
	}
	if out := h.Handle(9, MakeBroadcastAll([]byte{1})); len(out) != 0 {
		t.Fatalf("spectator broadcast relayed")
	}
	out = h.Handle(2, MakeBroadcastSectors([]uint32{30, 10, 20}, []byte{1}))
	got := map[int]uint32{}
	for _, d := range out {
		m, _ := Decode(d.Pkt)
		if _, dup := got[d.To]; dup || m.Kind != RelaySector {
			t.Fatalf("relay %+v", d)
		}
		got[d.To] = m.Sector
	}
	if len(got) != 2 || got[1] != 10 || got[9] != 10 {
		t.Fatalf("relays %v", got)
	}

	// a legacy hub sends no ack flags and drops set-sectors:
	l := NewHub(func() time.Time { return time.Unix(1, 0) })
	l.Legacy = true
	b, _ := MakeJoin(&Join{JoinSeq: 1, SessionID: 1, Group: "g", Name: "p", Flags: JoinSpectator})
	if m, _ := Decode(l.Handle(1, b)[0].Pkt); m.Kind != JoinAck || m.AckFlags != 0 || m.PlayerIndex != 0 {
		t.Fatalf("legacy ack %+v", m)
	}
	if out := l.Handle(1, MakeSetSectors(1, []uint32{1})); len(out) != 0 {
		t.Fatalf("legacy set-sectors answered")
	}
}

// Watching: a player that joined with JoinWatchable is told how many clients watch it, and its broadcast-watchers go to
// them alone, as relay-all.
func TestHubWatching(t *testing.T) {
	h := NewHub(func() time.Time { return time.Unix(1, 0) })
	join := func(conn int, flags uint8) []Delivery {
		b, _ := MakeJoin(&Join{JoinSeq: 1, SessionID: uint64(conn), Group: "g", Name: "p", Flags: flags})
		return h.Handle(conn, b)
	}
	watched := func(out []Delivery, to int) (n int, ok bool) {
		for _, d := range out {
			if m, _ := Decode(d.Pkt); d.To == to && m.Kind == Watched {
				n, ok = int(m.Watchers), true
			}
		}
		return
	}
	join(1, JoinWatchable) // index 0
	join(2, JoinWatchable) // index 1
	join(3, 0)             // index 2, an older client
	join(9, JoinSpectator)

	out := h.Handle(9, MakeSetWatching(1, []uint16{0, 2}))
	if m, _ := Decode(out[0].Pkt); out[0].To != 9 || m.Kind != WatchAck || m.WatchSeq != 1 {
		t.Fatalf("watch ack %+v", m)
	}
	if n, ok := watched(out, 1); !ok || n != 1 {
		t.Fatalf("player 0 told %d %v", n, ok)
	}
	if _, ok := watched(out, 3); ok {
		t.Fatalf("an older client told it's watched")
	}
	// a player watching itself doesn't count; one watching another does:
	out = h.Handle(2, MakeSetWatching(1, []uint16{0, 1}))
	if n, ok := watched(out, 1); !ok || n != 2 {
		t.Fatalf("player 0 told %d %v", n, ok)
	}
	if _, ok := watched(out, 2); ok {
		t.Fatalf("player 1 told it's watched by itself")
	}
	// the echo carries the count:
	out = h.Handle(1, MakeEcho(5))
	if m, _ := Decode(out[0].Pkt); m.Kind != EchoReply || !m.HasWatchers || m.Watchers != 2 {
		t.Fatalf("echo %+v", m)
	}
	out = h.Handle(3, MakeEcho(5))
	if m, _ := Decode(out[0].Pkt); m.Kind != EchoReply || m.HasWatchers {
		t.Fatalf("older client's echo %+v", m)
	}
	// broadcast-watchers reach the watchers only:
	out = h.Handle(1, MakeBroadcastWatchers([]byte{7}))
	got := map[int]bool{}
	for _, d := range out {
		if m, _ := Decode(d.Pkt); m.Kind == RelayAll && m.PlayerIndex == 0 && m.Data[0] == 7 {
			got[d.To] = true
		}
	}
	if len(got) != 2 || !got[9] || !got[2] {
		t.Fatalf("broadcast-watchers went to %v", got)
	}
	if out = h.Handle(2, MakeBroadcastWatchers([]byte{7})); len(out) != 0 {
		t.Fatalf("an unwatched player's broadcast-watchers went to %d", len(out))
	}
	// an older seq is ignored but acked:
	out = h.Handle(9, MakeSetWatching(0, nil))
	if n := h.Watchers(0); n != 2 {
		t.Fatalf("an old set-watching applied: %d", n)
	}
	// watchers leaving:
	out = h.Handle(9, MakeLeave())
	if n, ok := watched(out, 1); !ok || n != 1 {
		t.Fatalf("player 0 told %d %v after the spectator left", n, ok)
	}
	out = h.Handle(2, MakeLeave())
	if n, ok := watched(out, 1); !ok || n != 0 {
		t.Fatalf("player 0 told %d %v after player 1 left", n, ok)
	}
}
