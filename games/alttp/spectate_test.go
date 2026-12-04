package alttp

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"o2/client/protocol05"
	"o2/games"
	"o2/games/alttp/spectate"
	"o2/snes"
	"o2/util/bsnesheadless"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"
)

// spectatorScenario is three players in the group and, optionally, a spectator watching all three of them.
type spectatorScenario struct {
	*skScenario
	spec *gameSync

	// what the spectator sent, by kind:
	specSent map[protocol05.Kind]int
	// each player sector broadcast: whether the spectator was in its target sector when it was sent, and how many
	// copies the spectator got:
	bcasts []*specBroadcast
	// the broadcast of each (player, data) not yet delivered to the spectator:
	pending map[string]*specBroadcast
	// the frame number, and the frame each player last moved on:
	frameNo int
	moved   [3]int
}

type specBroadcast struct {
	from    int
	frame   int
	sectors []uint32
	inside  bool
	got     int
}

const specConn = 3

func createTestSpectator(t *testing.T, name string) *gameSync {
	t.Helper()
	e, rom, err := createTestEmulator("VT test", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	gs := &gameSync{e: e, g: CreateTestGame(rom, e)}
	gs.g.local.NameF = name
	gs.c = &testClient{Rd: make(chan []byte, 4096), Wr: make(chan []byte, 100), spectator: true}
	gs.g.ProvideClient(gs.c)
	gs.g.strictMessages = true
	return gs
}

func newSpectatorScenario(t *testing.T, withSpectator bool) *spectatorScenario {
	h := &spectatorScenario{
		skScenario: newSKScenario(t, 3),
		specSent:   make(map[protocol05.Kind]int),
		pending:    make(map[string]*specBroadcast),
	}
	// a fixed server clock, so that the runs with and without the spectator see the same server times:
	h.s.Now = time.Unix(1700000000, 0)
	if !withSpectator {
		return h
	}
	h.spec = createTestSpectator(t, "watcher")
	h.s.Clients = append(h.s.Clients, h.spec.c)
	h.s.onRequest = func(from int, pkt []byte) {
		kind, body, err := protocol05.Header(pkt)
		if err != nil {
			t.Fatalf("c[%d] sent a bad packet", from)
		}
		if from == specConn {
			h.specSent[kind]++
			if !spectatorAllowed(kind) {
				t.Errorf("spectator sent %s", kind)
			}
			return
		}
		if kind != protocol05.BroadcastSector && kind != protocol05.BroadcastSectors {
			return
		}
		q, _ := protocol05.DecodeRequest(pkt)
		b := &specBroadcast{from: from, frame: h.frameNo, sectors: q.Sectors}
		for _, sec := range q.Sectors {
			b.inside = b.inside || slices.Contains(h.s.hub.Sectors(specConn), sec)
		}
		h.bcasts = append(h.bcasts, b)
		h.pending[fmt.Sprintf("%d:%x", from, q.Data)] = b
		_ = body
	}
	h.s.onDeliver = func(from, to int, pkt []byte) {
		if k, _, _ := protocol05.Header(pkt); from == specConn && to != specConn && k != protocol05.Watched {
			// (the server tells the players it watches that they're watched, so they send their OAM tables)
			t.Errorf("the spectator's packet reached c[%d]", to)
		}
		if to != specConn {
			return
		}
		m, err := protocol05.Decode(pkt)
		if err != nil || m.Kind != protocol05.RelaySector {
			return
		}
		key := fmt.Sprintf("%d:%x", from, m.Data)
		if b := h.pending[key]; b != nil {
			b.got++
		} else {
			t.Errorf("spectator got a relay-sector from c[%d] that wasn't sent", from)
		}
	}

	// the spectator joins once the players are there, and watches all three:
	h.spec.g.SetSpectatedPlayers([]string{"g1", "g2", "g3"})
	h.specTick()
	if !h.spec.g.net.spectator || h.spec.g.local.Index() >= 0 {
		t.Fatalf("spectator not joined as a spectator")
	}
	if !h.spec.g.net.multiSector {
		t.Fatalf("hub without multi-sector")
	}
	return h
}

// specTick lets the spectator handle what it received and send what it would on a frame (it has no SNES).
func (h *spectatorScenario) specTick() {
	if h.spec == nil {
		return
	}
	g := h.spec.g
	for i := 0; i < 4; i++ {
		gameHandleNet(g)
		g.processResetMessages(time.Now())
		g.tickNet(time.Now())
		g.sendEcho()
		g.tickReset(time.Now())
		g.sendRunTimingBeat()
		h.s.HandleAllClients(nil)
	}
}

func (h *spectatorScenario) frame() {
	h.frameNo++
	for _, gs := range h.gs {
		gs.g.cooldownTime = time.Time{}
		gs.runFrame(h.t)
		gs.g.processResetMessages(time.Now())
		gs.g.tickReset(time.Now())
		h.s.HandleAllClients(nil)
	}
	h.specTick()
	h.s.AdvanceTime(17 * time.Millisecond)
}

func (h *spectatorScenario) frames(n int) {
	for i := 0; i < n; i++ {
		h.frame()
	}
}

func (h *spectatorScenario) script() {
	// three players in three places: two rooms and an overworld area:
	h.inRoom(0, rmRoom)
	h.inRoom(1, rmOtherRoom)
	h.inArea(2, 0x2C)
	for i := range h.gs {
		h.gs[i].g.SetTTL(h.gs[i].g.local, 255)
		h.gs[i].g.local.SRAM.data[0x340] = uint8(i + 1)
	}
	h.frames(20)

	// they move, so the spectator's sectors change: g2 joins g1's room, g3 goes to another area, g1 to the overworld:
	h.inRoom(1, rmRoom)
	h.moved[1] = h.frameNo
	h.frames(10)
	h.inArea(2, 0x1E)
	h.moved[2] = h.frameNo
	h.frames(10)
	h.inArea(0, 0x2C)
	h.moved[0] = h.frameNo
	h.frames(10)

	// a group reset, then everyone back in place:
	h.gs[0].g.initiateReset(time.Now())
	for i := 0; i < 40; i++ {
		h.frame()
		time.Sleep(time.Millisecond)
	}
	h.frames(20)
}

// TestSpectator_SendsNothing runs three players through rooms, areas and a group reset with a spectator watching
// all of them: the spectator sends nothing but control packets, gets each player's sector messages exactly once
// while it's in their sector, and the players end up exactly as they do without it.
func TestSpectator_SendsNothing(t *testing.T) {
	h := newSpectatorScenario(t, true)
	h.script()

	for kind := range h.specSent {
		if !spectatorAllowed(kind) {
			t.Errorf("spectator sent %s", kind)
		}
	}
	if h.specSent[protocol05.SetSectors] == 0 || h.specSent[protocol05.JoinGroup] == 0 {
		t.Errorf("spectator sent %v", h.specSent)
	}
	if n := h.spec.g.net.refusedTotal.Load(); n != 0 {
		t.Logf("spectator gate refused %d packets", n)
	}

	// every player's sector packets reach the spectator once while it's in the sector, which it is for each of them a
	// few frames after they move:
	const settle = 3
	inside := 0
	for _, b := range h.bcasts {
		want := 0
		if b.inside {
			want = 1
			inside++
		}
		if b.got != want {
			t.Errorf("frame %d: c[%d]'s sector packet to %x reached the spectator %d times; want %d", b.frame, b.from,
				b.sectors, b.got, want)
		}
		if !b.inside && b.frame > h.moved[b.from]+settle && b.frame > settle {
			t.Errorf("frame %d: spectator not in c[%d]'s sector %x (in %x)", b.frame, b.from, b.sectors,
				h.s.hub.Sectors(specConn))
		}
	}
	if inside == 0 {
		t.Fatalf("no sector packets reached the spectator")
	}
	t.Logf("%d player sector packets, %d while the spectator was in their sector; spectator sent %v", len(h.bcasts), inside, h.specSent)

	// the players' games are byte-identical to a run without the spectator, but for their whole OAM table, which
	// they copy for it while it watches (the gate, the copy, and remoteFrame starting the lines later the copy takes):
	ref := newSpectatorScenario(t, false)
	ref.script()
	watched := func(sram []byte) []byte {
		s := append([]byte(nil), sram...)
		s[gatesAddr&0x7FFF] &^= gateFullOAM
		clear(s[fullOAMAddr&0x7FFF : (fullOAMAddr+fullOAMSize)&0x7FFF])
		clear(s[(remoteReplayAddr+rpStartLine)&0x7FFF : (remoteReplayAddr+rpStartLine+2)&0x7FFF])
		return s
	}
	for i := range h.gs {
		if !bytes.Equal(h.gs[i].e.WRAM[:], ref.gs[i].e.WRAM[:]) {
			t.Errorf("g%d: WRAM differs with a spectator: first at $%04x", i+1, firstDiff(h.gs[i].e.WRAM[:], ref.gs[i].e.WRAM[:]))
		}
		if a, b := watched(h.gs[i].e.SRAM[:]), watched(ref.gs[i].e.SRAM[:]); !bytes.Equal(a, b) {
			t.Errorf("g%d: SRAM differs with a spectator: first at $%04x", i+1, firstDiff(a, b))
		}
		if h.gs[i].e.SRAM[gatesAddr&0x7FFF]&gateFullOAM == 0 {
			t.Errorf("g%d: watched without its full OAM gate", i+1)
		}
		if n, m := len(h.gs[i].g.RemotePlayers()), len(ref.gs[i].g.RemotePlayers()); n != m {
			t.Errorf("g%d: %d remote players with a spectator, %d without", i+1, n, m)
		}
	}
}

func firstDiff(a, b []byte) int {
	for i := range a {
		if a[i] != b[i] {
			return i
		}
	}
	return -1
}

// A spectator joining a group without players gets told and retries; an older server that makes it a player is left
// at once; a server without multi-sector gets one join-sector.
func TestSpectator_JoinCases(t *testing.T) {
	spec := createTestSpectator(t, "watcher")
	s := &testServer{Clients: []*testClient{nil, spec.c}, Now: time.Unix(1700000000, 0)}
	var notes []string
	spec.g.Notifications.Subscribe(observerFunc(func(n string) { notes = append(notes, n) }))
	spec.g.tickNet(time.Now())
	for len(spec.c.Wr) > 0 {
		_ = s.HandleMessageFromClient(nil, 1, <-spec.c.Wr)
	}
	gameHandleNet(spec.g)
	if spec.g.net.noGroupUntil.IsZero() || !slices.Contains(notes, "group has no players yet") {
		t.Fatalf("no-group not handled: %v", notes)
	}
	// it waits before joining again:
	spec.g.tickNet(time.Now().Add(time.Second))
	if len(spec.c.Wr) != 0 {
		t.Fatalf("rejoined too soon")
	}

	// a legacy server: the spectator leaves at once and stops joining:
	legacy := createTestSpectator(t, "watcher")
	ls := &testServer{Clients: []*testClient{legacy.c}, Now: time.Unix(1700000000, 0), hub: protocol05.NewHub(time.Now)}
	ls.hub.Legacy = true
	legacy.g.tickNet(time.Now())
	ls.HandleAllClients(nil)
	gameHandleNet(legacy.g)
	var sent []protocol05.Kind
	for len(legacy.c.Wr) > 0 {
		k, _, _ := protocol05.Header(<-legacy.c.Wr)
		sent = append(sent, k)
	}
	if !slices.Contains(sent, protocol05.LeaveGroup) || legacy.g.net.joinAcked || !legacy.g.net.authBlocked {
		t.Fatalf("legacy server: sent %v, acked %v", sent, legacy.g.net.joinAcked)
	}
	legacy.g.tickNet(time.Now().Add(time.Second))
	if len(legacy.c.Wr) != 0 {
		t.Fatalf("legacy server: joined again")
	}
}

type observerFunc func(n string)

func (f observerFunc) Notify(object interface{}) { f(object.(string)) }

// Remote players' sprite palettes and follower chr bindings are kept, but players still draw only Link's chrs.
func TestSpectator_KeepsPalettesAndFollowerChrs(t *testing.T) {
	h := newSKScenario(t, 1)
	g := h.gs[0].g
	p := &g.players[5]
	pal := []byte{0b0000_0101}
	for k := 0; k < 2; k++ {
		for c := 0; c < 16; c++ {
			pal = append(pal, uint8(k*16+c), 0x7C)
		}
	}
	if err := g.DeserializeSpritePalettes(p, bytes.NewReader(pal)); err != nil {
		t.Fatal(err)
	}
	if p.Sprites.palMask != 0b0101 || p.Sprites.palettes[0][3] != 0x7C03 || p.Sprites.palettes[2][15] != 0x7C1F {
		t.Fatalf("palettes %02x %04x %04x", p.Sprites.palMask, p.Sprites.palettes[0][3], p.Sprites.palettes[2][15])
	}
	// Link's chrs $00.. and the follower's $20..:
	chrs := []byte{2, 0x00, 2, factLinkGraphics, 0x10, 0x00, 0x20, 4, factFollowerGraphics, 0x08, 0x00}
	if err := g.DeserializeSpriteChrs(p, bytes.NewReader(chrs)); err != nil {
		t.Fatal(err)
	}
	if c := p.Sprites.chrs[0x23]; !c.ok || c.fact != factFollowerGraphics || c.tile != 0x0B {
		t.Fatalf("follower chr $23 %+v", c)
	}
	if got := g.remoteChrTile(&p.Sprites, 0x23); got != noUniqTile {
		t.Fatalf("player draws a follower chr as tile %x", got)
	}
	if got := g.remoteChrTile(&p.Sprites, 0x01); got != 0x11 {
		t.Fatalf("Link chr $01 drawn as %x", got)
	}
}

// The spectator downloads the facts of the players it watches only when they differ from the ones it builds from the
// ROM.
func TestSpectator_FetchesFacts(t *testing.T) {
	h := newSpectatorScenario(t, true)
	// everyone builds the same facts from the ROM (the test ROM has no graphics, so they're made up here):
	link, follower := bytes.Repeat([]byte{0x11}, 3000), bytes.Repeat([]byte{0x22}, 2000)
	setFacts := func(g *Game, follower []byte) {
		f := &g.facts
		f.init()
		f.built = true
		f.local[factLinkGraphics] = &localFact{data: link}
		f.local[factFollowerGraphics] = &localFact{data: follower}
	}
	for _, gs := range h.gs {
		setFacts(gs.g, follower)
	}
	setFacts(h.spec.g, follower)
	h.inRoom(0, rmRoom)
	h.inRoom(1, rmRoom)
	h.inArea(2, 0x2C)
	for i := range h.gs {
		h.gs[i].g.SetTTL(h.gs[i].g.local, 255)
	}
	h.frames(60)
	if n := h.specSent[protocol05.FactGet]; n != 0 {
		t.Fatalf("spectator downloaded facts it has: %d fact-gets", n)
	}
	for i := 0; i < 3; i++ {
		if l := h.spec.g.remoteFollowerFact(&h.spec.g.players[i], time.Now()); !l.same {
			t.Fatalf("g%d's follower fact not the local one: %+v", i+1, l.hash)
		}
	}

	// the spectator's own follower fact differs from the players' now:
	setFacts(h.spec.g, bytes.Repeat([]byte{0x33}, 2000))
	h.frames(60)
	if h.specSent[protocol05.FactGet] == 0 {
		t.Fatalf("spectator didn't download the follower fact")
	}
	for i := 0; i < 3; i++ {
		got := h.spec.g.remoteFollowerFact(&h.spec.g.players[i], time.Now())
		if got.data == nil || got.same || !bytes.Equal(got.data, follower) {
			t.Errorf("g%d's follower fact: %d bytes, same %v", i+1, len(got.data), got.same)
		}
		if l := h.spec.g.remoteLinkFact(&h.spec.g.players[i], time.Now()); !l.same {
			t.Errorf("g%d's Link fact not the local one", i+1)
		}
	}
}

// A view opened on the spectator's hub joins its player's sector, and the game publishes the players to it.
func TestSpectator_ViewsFollowPlayers(t *testing.T) {
	h := newSpectatorScenario(t, true)
	h.spec.g.SetSpectatedPlayers(nil)
	h.inRoom(0, rmRoom)
	h.inArea(1, 0x2C)
	h.inArea(2, 0x1E)
	for i := range h.gs {
		h.gs[i].g.SetTTL(h.gs[i].g.local, 255)
	}
	h.frames(5)
	if s := h.s.hub.Sectors(specConn); len(s) != 0 {
		t.Fatalf("spectator without views in sectors %x", s)
	}

	hub := h.spec.g.SpectateHub()
	v, err := hub.Open(1)
	if err != nil {
		t.Fatal(err)
	}
	v.SetPlayer("g2")
	h.frames(5)
	if s := h.s.hub.Sectors(specConn); !slices.Equal(s, []uint32{0x2C}) {
		t.Fatalf("spectator watching g2 in sectors %x", s)
	}
	w, _ := hub.Open(2)
	w.SetPlayer("g1")
	h.frames(5)
	if s := h.s.hub.Sectors(specConn); !slices.Equal(s, []uint32{0x2C, 0x010000 | uint32(rmRoom)}) {
		t.Fatalf("spectator watching g2 and g1 in sectors %x", s)
	}
	// the views draw from the players the game published:
	r := hub.Roster()
	if p := r.Player("g1"); p == nil || p.Location != 0x010000|uint32(rmRoom) || !p.InGame || len(p.SRAM) != 0x500 {
		t.Fatalf("g1 published as %+v", p)
	}
	if p := r.Player("g2"); p == nil || p.Location != 0x2C {
		t.Fatalf("g2 published as %+v", p)
	}
	if !slices.Equal(r.Sectors, []uint32{0x2C, 0x010000 | uint32(rmRoom)}) || !r.MultiSector {
		t.Fatalf("published sectors %x", r.Sectors)
	}
	v.Close()
	h.frames(5)
	if s := h.s.hub.Sectors(specConn); !slices.Equal(s, []uint32{0x010000 | uint32(rmRoom)}) {
		t.Fatalf("spectator watching g1 in sectors %x", s)
	}
	w.Close()
}

// The common sprite chrs built from the ROM are the ones the game loads into VRAM ($4400-$4FFF), in the underworld
// and in the light world. Needs bsnes-headless and a save next to the repository.
func TestSpectator_CommonChrsMatchGame(t *testing.T) {
	const romPath = "../../../alttp-us.sfc"
	if _, err := os.Stat("../../../alttp-us.srm"); err != nil {
		t.Skip(err)
	}
	contents, err := os.ReadFile(romPath)
	if err != nil {
		t.Skip(err)
	}
	rom, err := snes.NewROM("alttp-us.sfc", contents)
	if err != nil {
		t.Fatal(err)
	}
	g := NewGame(rom)
	tables, err := g.commonSpriteChrs()
	if err != nil {
		t.Fatal(err)
	}
	emu := bsnesheadless.Start(t, "../../../bsnes-as/bsnes/out/bsnes-headless", romPath, "--sram=../../../alttp-us.srm")
	emu.ScriptLoad()
	emu.ALTTPPlaying()
	compare := func(where string, table []byte) {
		t.Helper()
		vram := emu.VRAM(0x4000, 0x1000)
		bad, n := 0, 0
		for i, w := range vram {
			if chr := uint16(i / 16); chr < 0x40 && !spectate.IsStaticChr(chr) {
				continue
			}
			n++
			if binary.LittleEndian.Uint16(table[i*2:]) != w {
				bad++
			}
		}
		if bad != 0 {
			t.Errorf("%s: %d of %d words of the static chrs and chrs $40-$FF differ from VRAM", where, bad, n)
		}
	}
	compare("underworld", tables[spectate.CommonUnderworld])

	// the rupees' chrs $0B and $1B are one of the frames built from the ROM:
	rupees, err := g.rupeeChrs()
	if err != nil {
		t.Fatal(err)
	}
	vram := emu.VRAM(0x4000+0x0B*16, 0x110)
	var top, bottom []byte
	for i := 0; i < 16; i++ {
		top = binary.LittleEndian.AppendUint16(top, vram[i])
		bottom = binary.LittleEndian.AppendUint16(bottom, vram[0x100+i])
	}
	found := false
	for f := 0; f < 3; f++ {
		found = found || bytes.Equal(rupees[f*64:f*64+32], top) && bytes.Equal(rupees[f*64+32:f*64+64], bottom)
	}
	if !found {
		t.Errorf("the rupees' chrs in VRAM are none of the 3 frames built from the ROM")
	}

	// out of the house:
	walk := func(button string, done func() bool) {
		emu.Do("input 1 %s", button)
		for i := 0; i < 60 && !done(); i++ {
			emu.Do("frame 4")
		}
		emu.Do("input 1")
	}
	emu.Do("frame 600")
	walk("right", func() bool { return false })
	emu.Do("frame 60")
	walk("down", func() bool { return emu.U16(0x7E0020) >= 0x2190 })
	walk("right", func() bool { return emu.U16(0x7E0022) >= 0x0978 })
	walk("down", func() bool { return emu.Read(0x7E0010, 1)[0] != 0x07 })
	emu.ALTTPWaitPlaying()
	if m := emu.Read(0x7E0010, 1)[0]; m != 0x09 {
		t.Fatalf("not outside: module $%02x", m)
	}
	compare("light world", tables[spectate.CommonLightWorld])
}

// A player can watch the others in Spectate views: it joins their sectors after its own, the views draw from the
// players the game publishes, and closing the views leaves only its own sector. Its own game still only draws who is
// in its room.
func TestSpectator_PlayerWatches(t *testing.T) {
	h := newSpectatorScenario(t, false)
	h.inRoom(0, rmRoom)
	h.inRoom(1, rmOtherRoom)
	h.inArea(2, 0x1E)
	for i := range h.gs {
		h.gs[i].g.SetTTL(h.gs[i].g.local, 255)
		// a bow for everyone, in the SRAM the views draw from:
		h.gs[i].e.WRAM[0xF340] = 1
	}
	own := []uint32{0x010000 | uint32(rmRoom)}
	// the sector relays g1 gets from g2:
	relays, sent := 0, 0
	h.s.onRequest = func(from int, pkt []byte) {
		if k, _, err := protocol05.Header(pkt); err == nil && from == 1 && (k == protocol05.BroadcastSector || k == protocol05.BroadcastSectors) {
			sent++
		}
	}
	h.s.onDeliver = func(from, to int, pkt []byte) {
		if m, err := protocol05.Decode(pkt); err == nil && from == 1 && to == 0 && m.Kind == protocol05.RelaySector {
			relays++
		}
	}
	g := h.gs[0].g
	hub := g.SpectateHub()
	v, err := hub.Open(1)
	if err != nil {
		t.Fatal(err)
	}
	v.SetPlayer("g2")
	w, _ := hub.Open(2)
	w.SetPlayer("g3")
	// the local player's own view adds no sector:
	x, _ := hub.Open(3)
	x.SetPlayer("g1")
	h.frames(10)
	if s := h.s.hub.Sectors(0); !slices.Equal(s, []uint32{0x1E, 0x010000 | uint32(rmRoom), 0x010000 | uint32(rmOtherRoom)}) {
		t.Fatalf("g1 watching g2 and g3 in sectors %x", s)
	}
	r := hub.Roster()
	if p := r.Player("g2"); p == nil || p.Location != 0x010000|uint32(rmOtherRoom) || p.Updated.IsZero() {
		t.Fatalf("g2 published as %+v", p)
	}
	if p := r.Player("g3"); p == nil || p.Location != 0x1E {
		t.Fatalf("g3 published as %+v", p)
	}
	// g2's sector messages reach g1 now that it's in g2's sector:
	if relays == 0 {
		t.Errorf("g1 got no sector messages from g2 (it sent %d)", sent)
	}
	// g1 watching itself draws what it sends: the same as g2 watching g1 draws:
	g2 := h.gs[1].g
	y, _ := g2.SpectateHub().Open(1)
	y.SetPlayer("g1")
	h.frames(40)
	self, other := hub.Roster().Player("g1"), g2.SpectateHub().Roster().Player("g1")
	if self == nil || other == nil {
		t.Fatalf("g1 published by itself as %+v, by g2 as %+v", self, other)
	}
	if self.Index != other.Index || self.Location != other.Location || self.Module != other.Module ||
		self.X != other.X || self.Y != other.Y || self.XOffs != other.XOffs || self.YOffs != other.YOffs ||
		!slices.Equal(self.SRAM, other.SRAM) || !slices.Equal(self.Sprites, other.Sprites) ||
		!reflect.DeepEqual(self.Chrs, other.Chrs) ||
		self.BGOffsValid != other.BGOffsValid || self.BG1XOffs != other.BG1XOffs || self.BG1YOffs != other.BG1YOffs || self.Palettes != other.Palettes || self.PalMask != other.PalMask ||
		!slices.Equal(self.Map16, other.Map16) || self.Map16Loc != other.Map16Loc ||
		!slices.Equal(self.LinkFact, other.LinkFact) || !slices.Equal(self.FollowerFact, other.FollowerFact) {
		t.Errorf("g1 by itself:\n%+v\nby g2:\n%+v", self, other)
	}
	if self.Location != 0x010000|uint32(rmRoom) || self.SRAM[0x340] != 1 || self.Updated.IsZero() {
		t.Errorf("g1 by itself at $%06x, sram[$340] %d, updated %v", self.Location, self.SRAM[0x340], self.Updated)
	}
	y.Close()
	v.Close()
	w.Close()
	x.Close()
	h.frames(5)
	if s := h.s.hub.Sectors(0); !slices.Equal(s, own) {
		t.Fatalf("g1 after closing its views in sectors %x", s)
	}
}

// A player's view of itself works without the server: out of a group (here not connected), o2 decodes what it would
// send into its own view, its OAM table included, and sends nothing. The Spectate page gets the player as game/self.
func TestSpectator_SelfOffline(t *testing.T) {
	h := newSpectatorScenario(t, false)
	h.inRoom(0, rmRoom)
	gs := h.gs[0]
	gs.e.WRAM[0xF340] = 1
	g := gs.g
	// joined, then the server is lost, as the game loop handles it (the sectors it was in stay behind):
	h.frames(10)
	if g.local.Index() < 0 || len(g.net.sectors) == 0 {
		t.Fatalf("g1 didn't join: index %d, sectors %x", g.local.Index(), g.net.sectors)
	}
	gs.c.down = true
	g.netDisconnected()
	for i := range g.players {
		g.DecTTL(&g.players[i], 255)
		g.players[i].IndexF = -1
	}
	sent := 0
	h.s.onRequest = func(from int, pkt []byte) {
		if from == 0 {
			sent++
		}
	}
	if vm := g.selfViewModel(); vm == nil || vm.Name != "g1" || !vm.Local || vm.Index != -1 {
		t.Fatalf("game/self: %+v", vm)
	}
	v, err := g.SpectateHub().Open(1)
	if err != nil {
		t.Fatal(err)
	}
	v.SetPlayer("g1")
	h.frames(40)
	p := g.SpectateHub().Roster().Player("g1")
	if p == nil {
		t.Fatalf("g1 isn't published to its own view")
	}
	if p.Location != 0x010000|uint32(rmRoom) || p.SRAM[0x340] != 1 || p.Updated.IsZero() || !p.InGame {
		t.Errorf("g1 by itself at $%06x, sram[$340] %d, updated %v, in game %v", p.Location, p.SRAM[0x340], p.Updated, p.InGame)
	}
	if gs.e.SRAM[gatesAddr&0x7FFF]&gateFullOAM == 0 {
		t.Errorf("the full OAM gate is off")
	}
	if sent != 0 {
		t.Errorf("g1 sent %d packets while not connected", sent)
	}
	v.Close()
}

// The local player's view decodes the pot shuffle tables its SRAM messages carry (it once had nowhere to keep them).
func TestSpectator_SelfPotTables(t *testing.T) {
	gs, err := createTestGameSyncPrep("VT test", nil, "g1", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	g := gs.g
	p := g.spectateSelfPlayer()
	var b bytes.Buffer
	b.WriteByte(0)
	_ = binary.Write(&b, binary.LittleEndian, potTablesSRAMOffs)
	_ = binary.Write(&b, binary.LittleEndian, uint16(2))
	b.Write([]byte{0x12, 0x34})
	if err := g.DeserializeSRAM(p, &b); err != nil {
		t.Fatal(err)
	}
	if p.Pots.data[0] != 0x12 || p.Pots.data[1] != 0x34 {
		t.Errorf("pot tables %x", p.Pots.data[:2])
	}
}

// Every local player of an o2 is drawn as the views draw the local player itself: the game whose views show another
// local player takes that player's own view of itself (with its OAM table and menus) from its game, and doesn't ask the
// server to watch it, while the other local player reads its OAM table for the views as if it watched itself.
func TestSpectator_LocalPeers(t *testing.T) {
	h := newSpectatorScenario(t, false)
	h.inRoom(0, rmRoom)
	h.inRoom(1, rmOtherRoom)
	h.inArea(2, 0x1E)
	for i := range h.gs {
		h.gs[i].g.SetTTL(h.gs[i].g.local, 255)
		h.gs[i].e.WRAM[0xF340] = uint8(i + 1)
	}
	h.frames(10)
	g1, g2 := h.gs[0].g, h.gs[1].g
	// g1 and g2 are local players of one o2; g3 is another o2's:
	peers := func() []games.Game { return []games.Game{g1, g2} }
	g1.ProvideLocalPeers(peers)
	g2.ProvideLocalPeers(peers)

	hub := g1.SpectateHub()
	v, err := hub.Open(1)
	if err != nil {
		t.Fatal(err)
	}
	v.SetPlayer("g2")
	w, _ := hub.Open(2)
	w.SetPlayer("g3")
	h.frames(40)
	g1.spectatePublish(time.Now())

	if !g2.spectatesSelf() || g2.spectateSelf == nil {
		t.Fatalf("g2 doesn't draw itself for g1's views")
	}
	if h.gs[1].e.SRAM[gatesAddr&0x7FFF]&gateFullOAM == 0 {
		t.Errorf("g2's full OAM gate is off")
	}
	if idx := g1.watchedIndexes(); !slices.Equal(idx, []uint16{uint16(h.gs[2].g.local.Index())}) {
		t.Errorf("g1 asks the server to watch %v; want g3's index alone", idx)
	}
	ps := g2.peerShared.Load()
	if ps == nil || ps.name != "g2" || ps.snap == nil {
		t.Fatalf("g2 shares %+v", ps)
	}
	p := hub.Roster().Player("g2")
	if p != ps.snap {
		t.Errorf("g1's views show g2 as %p, not as g2 shares itself (%p)", p, ps.snap)
	}
	if p.Location != 0x010000|uint32(rmOtherRoom) || p.SRAM[0x340] != 2 || !p.InGame {
		t.Errorf("g2 drawn at $%06x, sram[$340] %d, in game %v", p.Location, p.SRAM[0x340], p.InGame)
	}
	n := 0
	for _, q := range hub.Roster().Players {
		if q.Name == "g2" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("g2 is in g1's roster %d times", n)
	}

	// once no view shows it, g2 stops drawing itself:
	v.Close()
	w.Close()
	h.frames(10)
	if g2.spectatesSelf() || g2.spectateSelf != nil {
		t.Errorf("g2 still draws itself with no view of it")
	}
}

// The game over loads the GAME OVER letters' chrs over chrs $40-$5F of the misc sprites (Graphics_LoadChrHalfSlot's
// half slot 15), which the views draw from the common chrs with the game over's chrs in their place.
func TestSpectator_GameOverChrsMatchGame(t *testing.T) {
	const romPath = "../../../alttp-us.sfc"
	if _, err := os.Stat("../../../alttp-us.srm"); err != nil {
		t.Skip(err)
	}
	contents, err := os.ReadFile(romPath)
	if err != nil {
		t.Skip(err)
	}
	rom, err := snes.NewROM("alttp-us.sfc", contents)
	if err != nil {
		t.Fatal(err)
	}
	g := NewGame(rom)
	chrs, err := g.gameOverChrs()
	if err != nil {
		t.Fatal(err)
	}
	emu := bsnesheadless.Start(t, "../../../bsnes-as/bsnes/out/bsnes-headless", romPath, "--sram=../../../alttp-us.srm")
	emu.ScriptLoad()
	emu.ALTTPPlaying()
	emu.Do("frame 600")
	emu.ALTTPWaitPlaying()
	// half a heart left, and a heart of damage:
	emu.Do("write $7ef36d 04")
	emu.Do("write $7e0373 08")
	for i := 0; i < 200; i++ {
		b := emu.Read(0x7E0010, 2)
		if b[0] == 0x12 && b[1] >= 7 && b[1] <= 9 {
			break
		}
		emu.Do("frame 4")
	}
	if b := emu.Read(0x7E0010, 2); b[0] != 0x12 || b[1] < 7 {
		t.Fatalf("not in the game over: module $%02x submodule $%02x", b[0], b[1])
	}
	vram := emu.VRAM(0x4000+spectate.GameOverChr*16, spectate.GameOverChrCount*16)
	bad := 0
	for i, w := range vram {
		if binary.LittleEndian.Uint16(chrs[i*2:]) != w {
			bad++
		}
	}
	if bad != 0 || len(vram) != spectate.GameOverChrCount*16 {
		t.Errorf("%d of %d words of the game over's chrs differ from VRAM", bad, len(vram))
	}
}

// TestSpectator_MapSprites: a world map's sprite stream, with no view open, has the game publish every player, the
// local player too (drawn from what it sends, as its own view would), and joins no sectors.
func TestSpectator_MapSprites(t *testing.T) {
	h := newSpectatorScenario(t, false)
	h.inRoom(0, rmRoom)
	h.inRoom(1, rmOtherRoom)
	h.inArea(2, 0x1E)
	for i := range h.gs {
		h.gs[i].g.SetTTL(h.gs[i].g.local, 255)
	}
	g := h.gs[0].g
	hub := g.SpectateHub()
	m := hub.OpenMapSprites()
	h.frames(20)
	r := hub.Roster()
	for _, name := range []string{"g1", "g2", "g3"} {
		if r.Player(name) == nil {
			t.Errorf("%s not published to the map", name)
		}
	}
	if p := r.Player("g1"); p != nil && p.Location != 0x010000|uint32(rmRoom) {
		t.Errorf("g1 published at $%06x", p.Location)
	}
	if s := h.s.hub.Sectors(0); !slices.Equal(s, []uint32{0x010000 | uint32(rmRoom)}) {
		t.Errorf("g1 with a map open in sectors %x", s)
	}
	m.Close()
	if hub.HasMaps() {
		t.Error("the map's stream is still open")
	}
}
