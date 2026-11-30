package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/http/httptest"
	"o2/games/alttp/spectate"
	"o2/interfaces"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gobwas/ws"
	"github.com/gobwas/ws/wsutil"
)

type spectateCmdFake struct{ hub *spectate.Hub }

func (c *spectateCmdFake) CreateArgs() interfaces.CommandArgs { return nil }
func (c *spectateCmdFake) Execute(args interfaces.CommandArgs) error {
	*args.(**spectate.Hub) = c.hub
	return nil
}

// spectateHandler has the spectate command of each local player's game view ("game", "p/2/game", ...):
type spectateHandler map[string]*spectateCmdFake

func (h spectateHandler) CommandFor(view, command string) (interfaces.Command, error) {
	if cmd, ok := h[view]; ok && command == "spectate" {
		return cmd, nil
	}
	return nil, fmt.Errorf("no command")
}
func (h spectateHandler) NotifyViewTo(interfaces.ViewNotifier) {}

// TestSpectateSocket opens a view's socket, points it at a player and gets the frames of their room.
func TestSpectateSocket(t *testing.T) {
	rom, err := os.ReadFile("../../../alttp-us.sfc")
	if err != nil {
		t.Skip(err)
	}
	hub := spectate.NewHub(rom, nil)
	hub.Publish(&spectate.Roster{Players: []*spectate.PlayerSnapshot{{
		Name: "p", InGame: true, Module: 7, Location: 0x010104, XOffs: 0x900, YOffs: 0x2110, Updated: time.Now(),
		SRAM: make([]byte, 0x500),
	}}, Sectors: []uint32{0x010104}, MultiSector: true})
	s := NewWebServer("127.0.0.1:0")
	// player 2's views are their own; player 2's game is the one with the room:
	s.commandHandler = spectateHandler{
		"game":     &spectateCmdFake{spectate.NewHub(rom, nil)},
		"p/2/game": &spectateCmdFake{hub},
	}
	srv := httptest.NewServer(s.mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	base := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/spectate/3"
	p1, _, _, err := ws.Dial(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	defer p1.Close()
	url := base + "?p=2"
	conn, _, _, err := ws.Dial(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// the view is taken while its socket is open:
	if _, _, _, err := ws.Dial(ctx, url); err == nil {
		t.Errorf("view 3 opened twice")
	}
	if err = wsutil.WriteClientText(conn, []byte(`{"player":"p","camera":"game"}`)); err != nil {
		t.Fatal(err)
	}
	for {
		_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
		msg, op, err := wsutil.ReadServerData(conn)
		if err != nil {
			t.Fatal(err)
		}
		if op != ws.OpBinary || len(msg) != spectate.FrameSize {
			t.Fatalf("frame of %d bytes, op %v", len(msg), op)
		}
		if msg[4]&^spectate.StatusStale == spectate.StatusOK {
			if n := binary.LittleEndian.Uint16(msg[5:]); n != 0x104 {
				t.Fatalf("frame of room $%03x", n)
			}
			return
		}
	}
}
