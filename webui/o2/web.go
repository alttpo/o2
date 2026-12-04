package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"github.com/gobwas/ws"
	"github.com/gobwas/ws/wsutil"
	"image/png"
	"io"
	"log"
	"net"
	"net/http"
	"o2/games/alttp/underworldmap"
	"o2/games/alttp/worldmap"
	"o2/interfaces"
	"o2/snes"
	"o2/util"
	"o2/webui/dist"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type WebServer struct {
	listenAddr string

	commandHandler interfaces.ViewCommandHandler

	mux *http.ServeMux

	socketsRw sync.RWMutex
	sockets   []*Socket

	// broadcast channel to all sockets:
	q chan ViewModelUpdate

	// the underworld map of the loaded ROM, which /rom/underworld/events last started or found (underworldLock guards
	// overworldStream too):
	underworldLock   sync.Mutex
	underworldStream *underworldmap.Stream
	// the overworld's areas of the loaded ROM, which /rom/overworld/events last started or found:
	overworldStream *underworldmap.OverworldStream
}

type Socket struct {
	ws   *WebServer
	req  *http.Request
	conn net.Conn

	// write channel:
	q chan ViewModelUpdate
}

type ViewModelUpdate struct {
	View      string      `json:"v"`
	ViewModel interface{} `json:"m"`
}

// starts a web server with websockets support to enable bidirectional communication with the UI
func NewWebServer(listenAddr string) *WebServer {
	s := &WebServer{
		listenAddr: listenAddr,
		mux:        http.NewServeMux(),
		socketsRw:  sync.RWMutex{},
		sockets:    make([]*Socket, 0, 2),
		q:          make(chan ViewModelUpdate, 10),
	}

	// handle websockets:
	s.mux.Handle("/ws/", http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		conn, _, _, err := ws.UpgradeHTTP(req, rw)
		if err != nil {
			log.Println(err)
			rw.WriteHeader(400)
			return
		}
		log.Printf("Accepted websocket connection from %s\n", conn.RemoteAddr())

		// create the Socket to handle bidirectional communication:
		socket := NewSocket(s, req, conn)
		s.appendSocket(socket)

		// start by sending all view models to this new socket:
		s.commandHandler.NotifyViewTo(socket)
	}))

	// the spectator's views, a websocket each (see spectate.go):
	s.mux.Handle("/ws/spectate/", http.HandlerFunc(s.serveSpectate))
	s.mux.Handle("/ws/spectate/map", http.HandlerFunc(s.serveSpectateMap))

	// download the patched ROM:
	s.mux.Handle("/rom/patched.smc", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cmd, err := s.commandHandler.CommandFor(sessionView(r, "rom"), "patched")
		if err != nil {
			log.Println(err)
			http.NotFound(w, r)
			return
		}

		var rom *snes.ROM
		err = cmd.Execute(&rom)
		if err != nil {
			log.Println(err)
			http.NotFound(w, r)
			return
		}
		if rom == nil {
			http.NotFound(w, r)
			return
		}

		romName := rom.PatchedFilename()
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", romName))
		w.Header().Set("Content-Type", r.Header.Get("Content-Type"))
		http.ServeContent(w, r, romName, time.Now(), bytes.NewReader(rom.Contents))
	}))

	// the underworld map of the loaded ROM, streamed room by room as the rooms are drawn: the events tell which rooms
	// are ready, then each room's image and where Link can be in it are fetched by the map's id and the room:
	s.mux.Handle("/rom/underworld/events", http.HandlerFunc(s.serveUnderworldEvents))
	s.mux.Handle("/rom/underworld/room.png", http.HandlerFunc(s.serveUnderworldRoomPNG))
	s.mux.Handle("/rom/underworld/walk.json", http.HandlerFunc(s.serveUnderworldWalk))
	// the overworld's areas, drawn at full size area by area the same way, for the debug page's warp to a point:
	s.mux.Handle("/rom/overworld/events", http.HandlerFunc(s.serveOverworldEvents))
	s.mux.Handle("/rom/overworld/area.png", http.HandlerFunc(s.serveOverworldAreaPNG))
	s.mux.Handle("/rom/overworld/walk.json", http.HandlerFunc(s.serveOverworldWalk))
	// the light world and dark world maps, drawn from the loaded ROM:
	s.mux.Handle("/rom/lightworld.png", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.serveWorldMap(w, r, false)
	}))
	s.mux.Handle("/rom/darkworld.png", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.serveWorldMap(w, r, true)
	}))

	// access log file:
	s.mux.Handle("/log.txt", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, logFileName := filepath.Split(logPath)
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", logFileName))
		w.Header().Set("Content-Type", r.Header.Get("Content-Type"))
		http.ServeFile(w, r, logPath)
	}))

	// the debug page is the same web app as the root page; it picks the page to show from the path:
	s.mux.Handle("/debug", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, dist.Content, "debug.html")
	}))

	// the graphics the debug page draws the game's icons with, built from the ROM when requested:
	s.mux.Handle("/debug/gfx.json", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.commandHandler == nil {
			http.NotFound(w, r)
			return
		}
		cmd, err := s.commandHandler.CommandFor(sessionView(r, "game"), "debugGfx")
		if err != nil {
			http.NotFound(w, r)
			return
		}

		var gfx []byte
		if err = cmd.Execute(&gfx); err != nil {
			log.Println(fmt.Errorf("debug graphics: %w", err))
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(gfx)
	}))

	// serve static content from go-bindata:
	s.mux.Handle("/", MaxAge(http.FileServer(http.FS(dist.Content))))

	// DEBUG pprof:
	//s.mux.Handle("/debug/pprof/profile", http.HandlerFunc(pprof.Profile))

	// handle the broadcast channel:
	go s.handleBroadcast()

	return s
}

// sessionView names the view of the local player that the request's "p" query parameter gives, e.g. "p/2/game" for
// "?p=2"; without one it's the first player's.
func sessionView(r *http.Request, view string) string {
	if p := r.URL.Query().Get("p"); p != "" {
		return "p/" + p + "/" + view
	}
	return view
}

func (s *WebServer) appendSocket(socket *Socket) {
	s.socketsRw.Lock()
	defer s.socketsRw.Unlock()
	s.sockets = append(s.sockets, socket)
}

func (s *WebServer) removeSocket(k *Socket) {
	s.socketsRw.Lock()
	defer s.socketsRw.Unlock()

	for i, sk := range s.sockets {
		if sk == k {
			s.sockets = append(s.sockets[:i], s.sockets[i+1:]...)
			break
		}
	}
}

func (s *WebServer) Serve() error {
	// start server:
	return http.ListenAndServe(s.listenAddr, s.mux)
}

func (s *WebServer) NotifyView(view string, viewModel interface{}) {
	// send to the broadcast channel so that all connected websockets get the update:
	s.q <- ViewModelUpdate{
		View:      view,
		ViewModel: viewModel,
	}
}

func (s *WebServer) ProvideViewCommandHandler(commandHandler interfaces.ViewCommandHandler) {
	s.commandHandler = commandHandler
}

func (s *WebServer) handleBroadcast() {
	defer func() {
		if r := recover(); r != nil {
			util.LogPanic(r)
		}
	}()

	// read updates from the broadcast channel:
	for u := range s.q {
		s.socketsRw.RLock()
		sockets := s.sockets
		s.socketsRw.RUnlock()

		// broadcast to all connected sockets:
		for _, k := range sockets {
			k.q <- u
		}
	}
}

func NewSocket(s *WebServer, req *http.Request, conn net.Conn) *Socket {
	k := &Socket{
		ws:   s,
		req:  req,
		conn: conn,
		q:    make(chan ViewModelUpdate, 10),
	}

	go k.readHandler()
	go k.writeHandler()

	return k
}

func (k *Socket) NotifyView(view string, viewModel interface{}) {
	k.q <- ViewModelUpdate{
		View:      view,
		ViewModel: viewModel,
	}
}

type CommandRequest struct {
	View    string          `json:"v"`
	Command string          `json:"c"`
	Args    json.RawMessage `json:"a"`
}

func (k *Socket) readHandler() {
	// the reader is in control of the lifetime of the socket:
	defer func() {
		if err := recover(); err != nil {
			util.LogPanic(err)
		}

		log.Printf("Closing websocket connection to %s\n", k.conn.RemoteAddr())
		_ = k.conn.Close()

		// remove self from sockets array:
		k.ws.removeSocket(k)
	}()

	var (
		r       = wsutil.NewReader(k.conn, ws.StateServerSide)
		decoder = json.NewDecoder(r)
	)

	for {
		hdr, err := r.NextFrame()
		if err != nil {
			log.Println(fmt.Errorf("error reading next websocket frame: %w", err))
			break
		}
		if hdr.OpCode == ws.OpClose {
			break
		}

		switch hdr.OpCode {
		case ws.OpText:
			// read a JSON command request:
			var creq CommandRequest
			if err := decoder.Decode(&creq); err != nil {
				log.Println(fmt.Errorf("error reading json command request: %w", err))
				goto discard
			}

			// command handler:
			if k.ws.commandHandler == nil {
				log.Println("no view command handler provided!")
				goto discard
			}

			ce, err := k.ws.commandHandler.CommandFor(creq.View, creq.Command)
			if err != nil {
				log.Println(fmt.Errorf("error handling json command: %w", err))
				goto discard
			}

			// instantiate a specific args type for the command:
			args := ce.CreateArgs()
			if args != nil {
				// deserialize json:
				err = json.Unmarshal(creq.Args, args)
				if err != nil {
					log.Println(fmt.Errorf("error deserializing json command args: %w", err))
					goto discard
				}
			}

			// execute the command:
			err = ce.Execute(args)
			if err != nil {
				log.Println(fmt.Errorf("error handling json command within executor: %w", err))
				goto discard
			}
			break
		case ws.OpBinary:
			// data format:
			// [1] view name string length
			// [n] view name string
			// [1] command name string length
			// [n] command name string
			// [...] remaining data sent directly as []byte arg to command executor
			viewName, err := readTinyString(r)
			if err != nil {
				log.Println(fmt.Errorf("error reading binary command view name: %w", err))
				goto discard
			}
			commandName, err := readTinyString(r)
			if err != nil {
				log.Println(fmt.Errorf("error reading binary command command name: %w", err))
				goto discard
			}

			data, err := io.ReadAll(r)
			if err != nil {
				log.Println(fmt.Errorf("error reading binary command payload: %w", err))
				goto discard
			}

			// command handler:
			if k.ws.commandHandler == nil {
				log.Println("no view command handler provided!")
				goto discard
			}

			ce, err := k.ws.commandHandler.CommandFor(viewName, commandName)
			if err != nil {
				log.Println(fmt.Errorf("error handling binary command: %w", err))
				goto discard
			}

			// execute the command:
			err = ce.Execute(data)
			if err != nil {
				log.Println(fmt.Errorf("error handling binary command within executor: %w", err))
				goto discard
			}
			break
		}

		continue

	discard:
		if err := r.Discard(); err != nil {
			log.Println(fmt.Errorf("discard: %w", err))
		}
	}
}

func readTinyString(buf io.Reader) (value string, err error) {
	var valueLength uint8
	if err = binary.Read(buf, binary.LittleEndian, &valueLength); err != nil {
		return
	}

	valueBytes := make([]byte, valueLength)
	var n int
	n, err = buf.Read(valueBytes)
	if err != nil {
		return
	}
	if n < int(valueLength) {
		return
	}

	value = string(valueBytes)
	return
}

func (k *Socket) writeHandler() {
	defer func() {
		if err := recover(); err != nil {
			util.LogPanic(err)
		}
	}()

	var (
		w       = wsutil.NewWriter(k.conn, ws.StateServerSide, ws.OpText)
		encoder = json.NewEncoder(w)
	)

	// wait for ViewModelUpdates on the channel:
	for u := range k.q {
		var err error
		if err = encoder.Encode(&u); err != nil {
			log.Println(err)
			continue
		}
		if err = w.Flush(); err != nil {
			log.Println(err)
			continue
		}
	}
}

// serveUnderworldEvents streams the underworld map of the loaded ROM, before o2 patched it, as server-sent events:
// "map" with the map's id first, then "room" with the number of each room as soon as it is drawn (all those drawn
// before too), and "done" at the end, or "failed" with the error. Drawing every room takes a few seconds; the map of
// the last ROM is kept.
func (s *WebServer) serveUnderworldEvents(w http.ResponseWriter, r *http.Request) {
	rom, ok := s.unpatchedROM(w, r)
	if !ok {
		return
	}
	stream := underworldmap.Shared(rom)
	s.underworldLock.Lock()
	s.underworldStream = stream
	s.underworldLock.Unlock()

	serveMapEvents(w, r, stream.ID, "room", func(from int) ([]int, bool, error, <-chan struct{}) {
		rooms, done, err, changed := stream.Progress(from)
		ids := make([]int, len(rooms))
		for i, room := range rooms {
			ids[i] = int(room)
		}
		return ids, done, err, changed
	})
}

// serveMapEvents streams the progress of a map as server-sent events: "map" with its id, then an event named `item`
// with each room's or area's number as it is drawn, then "done" or "failed".
func serveMapEvents(w http.ResponseWriter, r *http.Request, id uint32, item string,
	progress func(from int) (items []int, done bool, err error, changed <-chan struct{})) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming is not supported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = fmt.Fprintf(w, "event: map\ndata: %d\n\n", id)
	flusher.Flush()

	sent := 0
	for {
		items, done, err, changed := progress(sent)
		for _, n := range items {
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %d\n\n", item, n)
		}
		sent += len(items)
		if done {
			if err != nil {
				_, _ = fmt.Fprintf(w, "event: failed\ndata: %s\n\n", strings.ReplaceAll(err.Error(), "\n", " "))
			} else {
				_, _ = fmt.Fprint(w, "event: done\ndata: \n\n")
			}
			flusher.Flush()
			return
		}
		flusher.Flush()
		select {
		case <-changed:
		case <-r.Context().Done():
			return
		}
	}
}

// underworldRoom returns the room of the ?room= of the underworld map whose id is in ?id=, or writes an error
// response if that map is no longer the current one or the room isn't drawn.
func (s *WebServer) underworldRoom(w http.ResponseWriter, r *http.Request) (*underworldmap.StreamRoom, bool) {
	q := r.URL.Query()
	id, err1 := strconv.ParseUint(q.Get("id"), 10, 32)
	room, err2 := strconv.ParseUint(q.Get("room"), 10, 16)
	if err1 != nil || err2 != nil {
		http.Error(w, "id and room are required", http.StatusBadRequest)
		return nil, false
	}
	s.underworldLock.Lock()
	stream := s.underworldStream
	s.underworldLock.Unlock()
	if stream == nil || uint64(stream.ID) != id {
		http.Error(w, "no such map", http.StatusNotFound)
		return nil, false
	}
	sr := stream.Room(uint16(room))
	if sr == nil {
		http.Error(w, "no such room", http.StatusNotFound)
		return nil, false
	}
	return sr, true
}

// serveUnderworldRoomPNG serves the image of a room of the underworld map, a quarter of its size unless ?full=1.
func (s *WebServer) serveUnderworldRoomPNG(w http.ResponseWriter, r *http.Request) {
	sr, ok := s.underworldRoom(w, r)
	if !ok {
		return
	}
	b := sr.Thumb
	if r.URL.Query().Get("full") == "1" {
		b = sr.PNG
	}
	w.Header().Set("Content-Type", "image/png")
	// the map's id is in the URL, so a room's image never changes:
	w.Header().Set("Cache-Control", "max-age=86400")
	_, _ = w.Write(b)
}

// underworldWalk is where Link can be in a room of the underworld map; see underworldmap.Walk.
type underworldWalk struct {
	Room     uint16 `json:"room"`
	Entrance uint8  `json:"entrance"`
	// Palace is the dungeon ($040C) Link is in in the room, $FF for caves and houses:
	Palace uint8 `json:"palace"`
	// Layers are the layers Link can be on: bit 0 BG1, bit 1 BG2:
	Layers uint8 `json:"layers"`
	// Cells is the base64 of the flags of the 64x64 cells of BG1 then BG2, one byte each:
	Cells []byte `json:"cells"`
}

// serveUnderworldWalk serves where Link can be in a room of the underworld map.
func (s *WebServer) serveUnderworldWalk(w http.ResponseWriter, r *http.Request) {
	sr, ok := s.underworldRoom(w, r)
	if !ok {
		return
	}
	walk := sr.Walk
	u := underworldWalk{Room: sr.Room.Room, Entrance: sr.Entrance, Palace: sr.Palace, Layers: walk.Layers}
	u.Cells = append(append(u.Cells, walk.Cells[0][:]...), walk.Cells[1][:]...)
	w.Header().Set("Content-Type", "application/json")
	// small, and what it says changes more often than the images do:
	w.Header().Set("Cache-Control", "no-cache")
	_ = json.NewEncoder(w).Encode(&u)
}

// serveOverworldEvents streams the overworld's areas of the loaded ROM as serveUnderworldEvents does its rooms, with
// "area" events.
func (s *WebServer) serveOverworldEvents(w http.ResponseWriter, r *http.Request) {
	rom, ok := s.unpatchedROM(w, r)
	if !ok {
		return
	}
	stream := underworldmap.SharedOverworld(rom)
	s.underworldLock.Lock()
	s.overworldStream = stream
	s.underworldLock.Unlock()

	serveMapEvents(w, r, stream.ID, "area", func(from int) ([]int, bool, error, <-chan struct{}) {
		areas, done, err, changed := stream.Progress(from)
		ids := make([]int, len(areas))
		for i, a := range areas {
			ids[i] = int(a)
		}
		return ids, done, err, changed
	})
}

// overworldArea returns the area of ?area= of the overworld whose id is in ?id=, or writes an error response.
func (s *WebServer) overworldArea(w http.ResponseWriter, r *http.Request) (*underworldmap.StreamArea, bool) {
	q := r.URL.Query()
	id, err1 := strconv.ParseUint(q.Get("id"), 10, 32)
	area, err2 := strconv.ParseUint(q.Get("area"), 10, 8)
	if err1 != nil || err2 != nil {
		http.Error(w, "id and area are required", http.StatusBadRequest)
		return nil, false
	}
	s.underworldLock.Lock()
	stream := s.overworldStream
	s.underworldLock.Unlock()
	if stream == nil || uint64(stream.ID) != id {
		http.Error(w, "no such map", http.StatusNotFound)
		return nil, false
	}
	sa := stream.Area(uint8(area))
	if sa == nil {
		http.Error(w, "no such area", http.StatusNotFound)
		return nil, false
	}
	return sa, true
}

// serveOverworldAreaPNG serves the image of an area at full size, or a quarter of its size with ?thumb=1.
func (s *WebServer) serveOverworldAreaPNG(w http.ResponseWriter, r *http.Request) {
	sa, ok := s.overworldArea(w, r)
	if !ok {
		return
	}
	b := sa.PNG
	if r.URL.Query().Get("thumb") == "1" {
		b = sa.Thumb
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "max-age=86400")
	_, _ = w.Write(b)
}

// overworldWalk is where Link can be in an area; see underworldmap.AreaWalk.
type overworldWalk struct {
	Area uint8 `json:"area"`
	// Size is the area's size in pixels; Cells has (Size/8)^2 cells, row by row:
	Size  int    `json:"size"`
	Cells []byte `json:"cells"`
}

// serveOverworldWalk serves where Link can be in an area.
func (s *WebServer) serveOverworldWalk(w http.ResponseWriter, r *http.Request) {
	sa, ok := s.overworldArea(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	_ = json.NewEncoder(w).Encode(&overworldWalk{Area: sa.Area.Area, Size: sa.Size, Cells: sa.Walk.Cells})
}

// unpatchedROM gets the contents of the loaded ROM before o2 patched it, or writes an error response if there is none.
func (s *WebServer) unpatchedROM(w http.ResponseWriter, r *http.Request) (rom []byte, ok bool) {
	if s.commandHandler == nil {
		http.NotFound(w, r)
		return nil, false
	}
	cmd, err := s.commandHandler.CommandFor(sessionView(r, "rom"), "unpatched")
	if err != nil {
		http.NotFound(w, r)
		return nil, false
	}
	if err = cmd.Execute(&rom); err != nil || rom == nil {
		http.Error(w, "no ROM is loaded", http.StatusServiceUnavailable)
		return nil, false
	}
	return rom, true
}

// serveWorldMap draws the light world map, or the dark world map if dark is set, from the loaded ROM, before o2
// patched it. It takes a few milliseconds, so it is drawn for every request.
func (s *WebServer) serveWorldMap(w http.ResponseWriter, r *http.Request, dark bool) {
	rom, ok := s.unpatchedROM(w, r)
	if !ok {
		return
	}

	m, err := worldmap.Generate(rom, dark)
	if err != nil {
		log.Println(fmt.Errorf("world map: %w", err))
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	var b bytes.Buffer
	if err = png.Encode(&b, m); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(b.Bytes())
}
