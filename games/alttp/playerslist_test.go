package alttp

import (
	"testing"
	"time"
)

// The local player is listed again after it loses the server and joins again, alone in the group: the SNES read that
// makes it active comes before the join ack gives it an index.
func TestPlayersList_LocalAfterReconnect(t *testing.T) {
	h := newSKScenario(t, 1)
	gs := h.gs[0]
	g := gs.g
	g.viewModels = testViewModels{}
	h.inDungeon(0, 0)
	frames := func(n int) {
		for i := 0; i < n; i++ {
			g.cooldownTime = time.Time{}
			gs.runFrame(t)
			h.s.HandleAllClients(nil)
			gameHandleNet(g)
			// the run loop's fastbeat:
			g.tickNet(time.Now())
			h.s.AdvanceTime(17 * time.Millisecond)
		}
	}
	listed := func() bool {
		g.NotifyView()
		vm, _ := g.viewModels.GetViewModel("game/players")
		pl, _ := vm.([]*PlayerViewModel)
		return len(pl) == 1 && pl[0].Local && pl[0].Index == g.local.Index()
	}
	frames(30)
	if !listed() {
		t.Fatal("local player not listed after joining")
	}
	// the server connection is lost, as the run loop handles it:
	g.noteServerLost(true)
	g.netDisconnected()
	for i := range g.players {
		g.DecTTL(&g.players[i], 255)
		g.players[i].IndexF = -1
	}
	if g.shouldUpdatePlayersList {
		g.updatePlayersList()
	}
	frames(30)
	if g.local.Index() < 0 {
		t.Fatal("didn't join again")
	}
	if !listed() {
		t.Fatal("local player not listed after joining again")
	}
}
