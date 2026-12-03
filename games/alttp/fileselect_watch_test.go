package alttp

import (
	"testing"
	"time"

	"o2/games"
)

// A player that stays in the file select sends nothing to the group but its menu state to its watchers, yet a player
// watching it from a game keeps it in its views, keeps watching it, and keeps getting its file select.
func TestMenuState_FileSelectWatchedByPlayer(t *testing.T) {
	h := newSpectatorScenario(t, false)
	h.inRoom(0, rmRoom)
	h.inRoom(1, rmOtherRoom)
	h.inArea(2, 0x1E)
	for i := range h.gs {
		h.gs[i].g.SetTTL(h.gs[i].g.local, 255)
	}
	h.frames(20)
	g1 := h.gs[0]
	g1.beforeEmulate = func() {
		e := g1.e
		e.WRAM[0x10], e.WRAM[0x11] = 0x01, 0x05
		e.WRAM[0x1A]++
		e.WRAM[0xC8] = 1
	}
	// g1 sits in the file select a while before anyone watches it:
	h.frames(600)
	g2 := h.gs[1].g
	v, _ := g2.SpectateHub().Open(1)
	v.SetPlayer("g1")
	// longer than a remote player's TTL lasts without messages:
	h.frames(600)
	q := g2.SpectateHub().Roster().Player("g1")
	if q == nil {
		t.Fatalf("g2's views lost g1 in the file select")
	}
	if q.Module != 0x01 || q.Menu == nil || q.Menu.FileSelectAt.IsZero() || q.Menu.SaveFilesAt.IsZero() {
		t.Fatalf("g2's view of g1's file select: module $%02x, menu %v", q.Module, q.Menu != nil)
	}
}

// A local player of the same o2 in the file select is drawn as a real screen by the other local players' views.
func TestSpectator_LocalPeerFileSelect(t *testing.T) {
	h := newSpectatorScenario(t, false)
	h.inRoom(0, rmRoom)
	h.inRoom(1, rmOtherRoom)
	h.inArea(2, 0x1E)
	for i := range h.gs {
		h.gs[i].g.SetTTL(h.gs[i].g.local, 255)
	}
	h.frames(10)
	g1, g2 := h.gs[0].g, h.gs[1].g
	peers := func() []games.Game { return []games.Game{g1, g2} }
	g1.ProvideLocalPeers(peers)
	g2.ProvideLocalPeers(peers)
	e2 := h.gs[1]
	e2.beforeEmulate = func() {
		e := e2.e
		e.WRAM[0x10], e.WRAM[0x11] = 0x01, 0x05
		e.WRAM[0x1A]++
		e.WRAM[0xC8] = 1
	}
	h.frames(600)
	v, _ := g1.SpectateHub().Open(1)
	v.SetPlayer("g2")
	h.frames(60)
	g1.spectatePublish(time.Now())
	q := g1.SpectateHub().Roster().Player("g2")
	if q == nil {
		t.Fatalf("g1's views don't have g2 in the file select")
	}
	if q.Module != 0x01 || q.Menu == nil || q.Menu.FileSelectAt.IsZero() || q.Menu.SaveFilesAt.IsZero() {
		t.Fatalf("g1's view of g2's file select: module $%02x, menu %+v", q.Module, q.Menu)
	}
}
