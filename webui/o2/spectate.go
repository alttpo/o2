package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"o2/games/alttp/spectate"
	"strconv"
	"strings"

	"github.com/gobwas/ws"
	"github.com/gobwas/ws/wsutil"
)

// serveSpectate serves /ws/spectate/{view}?p=<id>: one binary websocket per spectator view (1..8) of a local player
// (the first one without "p"; each player watches through their own game and connection). The view exists while
// its socket is open. The browser sends JSON text messages to point it at a player
// (spectate.View.Control); the server sends a frame (spectate.FrameSize bytes) whenever the picture changes, at most
// 60 a second.
func (s *WebServer) serveSpectate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/ws/spectate/"))
	if err != nil || id < 1 || id > spectate.MaxViews {
		http.Error(w, "views are numbered 1 to 8", http.StatusNotFound)
		return
	}
	if s.commandHandler == nil {
		http.NotFound(w, r)
		return
	}
	cmd, err := s.commandHandler.CommandFor(sessionView(r, "game"), "spectate")
	if err != nil {
		http.Error(w, "no game", http.StatusServiceUnavailable)
		return
	}
	var hub *spectate.Hub
	if err = cmd.Execute(&hub); err != nil || hub == nil {
		http.Error(w, "no game", http.StatusServiceUnavailable)
		return
	}
	view, err := hub.Open(id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	defer view.Close()

	conn, _, _, err := ws.UpgradeHTTP(r, w)
	if err != nil {
		log.Println(fmt.Errorf("spectate: view %d: %w", id, err))
		return
	}
	defer conn.Close()
	log.Printf("spectate: view %d opened by %s\n", id, conn.RemoteAddr())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// the reader ends the view when the socket closes:
	go func() {
		defer cancel()
		for {
			msg, op, err := wsutil.ReadClientData(conn)
			if err != nil {
				return
			}
			if op == ws.OpText {
				if err = view.Control(msg); err != nil {
					log.Println(fmt.Errorf("spectate: view %d: %w", id, err))
				}
			}
		}
	}()
	err = view.Run(ctx, func(frame []byte) error {
		return wsutil.WriteServerBinary(conn, frame)
	})
	log.Printf("spectate: view %d closed: %v\n", id, err)
}

// serveSpectateMap serves /ws/spectate/map?p=<id>: a binary websocket of the players' sprites for a world map
// (spectate.MapSprites), a message for each player whose sprites changed.
func (s *WebServer) serveSpectateMap(w http.ResponseWriter, r *http.Request) {
	if s.commandHandler == nil {
		http.NotFound(w, r)
		return
	}
	cmd, err := s.commandHandler.CommandFor(sessionView(r, "game"), "spectate")
	if err != nil {
		http.Error(w, "no game", http.StatusServiceUnavailable)
		return
	}
	var hub *spectate.Hub
	if err = cmd.Execute(&hub); err != nil || hub == nil {
		http.Error(w, "no game", http.StatusServiceUnavailable)
		return
	}
	conn, _, _, err := ws.UpgradeHTTP(r, w)
	if err != nil {
		log.Println(fmt.Errorf("spectate: map: %w", err))
		return
	}
	defer conn.Close()
	m := hub.OpenMapSprites()
	defer m.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// the reader ends the stream when the socket closes:
	go func() {
		defer cancel()
		for {
			if _, _, err := wsutil.ReadClientData(conn); err != nil {
				return
			}
		}
	}()
	_ = m.Run(ctx, func(msg []byte) error {
		return wsutil.WriteServerBinary(conn, msg)
	})
}
