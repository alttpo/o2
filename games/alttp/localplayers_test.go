package alttp

import (
	"context"
	"fmt"
	"io"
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

	for i := range gs {
		gs[i].g.ProvideQueue(&testQueue{E: gs[i].e})
		gs[i].g.Start()
	}
	time.Sleep(2 * time.Second)
	for i := range gs {
		gs[i].g.Stop()
	}
}
