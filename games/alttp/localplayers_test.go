package alttp

import (
	"context"
	"fmt"
	"io"
	"o2/games"
	"testing"
	"time"
)

// TestTwoGamesRunConcurrently runs the games of two local players at the same time in one process, as o2 does for
// several local players, so that the race detector finds any state the games share.
func TestTwoGamesRunConcurrently(t *testing.T) {
	gs := make([]gameSync, 2)
	clients := make([]*testClient, len(gs))
	for i := range gs {
		var err error
		gs[i], err = createTestGameSync("VT test", fmt.Sprintf("p%d", i+1), io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		clients[i] = gs[i].c
	}

	server := &testServer{Clients: clients}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = server.Run(ctx) }()

	// local players of one o2, each watching the other in its views (see spectate.go's local peers):
	peers := func() []games.Game { return []games.Game{gs[0].g, gs[1].g} }
	for i := range gs {
		gs[i].g.ProvideLocalPeers(peers)
		v, err := gs[i].g.SpectateHub().Open(1)
		if err != nil {
			t.Fatal(err)
		}
		defer v.Close()
		v.SetPlayer(fmt.Sprintf("p%d", 2-i))
	}
	for i := range gs {
		gs[i].g.ProvideQueue(&testQueue{E: gs[i].e})
		gs[i].g.Start()
	}
	time.Sleep(2 * time.Second)
	for i := range gs {
		gs[i].g.Stop()
	}
}
