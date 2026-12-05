package engine

import (
	"encoding/json"
	"fmt"
	"net"
	"o2/games"
	"o2/interfaces"
	"o2/snes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// the fake SNES driver: it detects devices "a" and "b", whose queues answer every read with zeros.

const testDriverName = "enginetest"

type testDevice struct {
	snes.DeviceDescriptorBase
}

func (d *testDevice) Base() *snes.DeviceDescriptorBase { return &d.DeviceDescriptorBase }
func (d *testDevice) GetId() string                    { return d.Id }
func (d *testDevice) GetDisplayName() string           { return "Test " + d.Id }

type testDriver struct {
	lock   sync.Mutex
	opened map[string]*testQueue
}

func (t *testDriver) Detect() ([]snes.DeviceDescriptor, error) {
	return []snes.DeviceDescriptor{
		&testDevice{snes.DeviceDescriptorBase{Id: "a"}},
		&testDevice{snes.DeviceDescriptorBase{Id: "b"}},
	}, nil
}

func (t *testDriver) Empty() snes.DeviceDescriptor { return &testDevice{} }

func (t *testDriver) Open(desc snes.DeviceDescriptor) (snes.Queue, error) {
	q := &testQueue{id: desc.GetId(), closed: make(chan struct{}), cmds: make(chan snes.CommandWithCompletion, 16)}
	go q.run()
	t.lock.Lock()
	t.opened[q.id] = q
	t.lock.Unlock()
	return q, nil
}

// queue returns the queue last opened for a device.
func (t *testDriver) queue(id string) *testQueue {
	t.lock.Lock()
	defer t.lock.Unlock()
	return t.opened[id]
}

var theTestDriver = &testDriver{opened: map[string]*testQueue{}}

type testQueue struct {
	id        string
	closeOnce sync.Once
	closed    chan struct{}
	cmds      chan snes.CommandWithCompletion
}

func (q *testQueue) run() {
	for {
		select {
		case <-q.closed:
			return
		case c := <-q.cmds:
			if _, ok := c.Command.(*snes.CloseCommand); ok {
				_ = q.Close()
				return
			}
			err := c.Command.Execute(q, make(chan struct{}, 16))
			if c.Completion != nil {
				c.Completion(c.Command, err)
			}
		}
	}
}

func (q *testQueue) Close() error {
	q.closeOnce.Do(func() { close(q.closed) })
	return nil
}

func (q *testQueue) isClosed() bool {
	select {
	case <-q.closed:
		return true
	default:
		return false
	}
}

func (q *testQueue) Closed() <-chan struct{} { return q.closed }

func (q *testQueue) Enqueue(cmd snes.CommandWithCompletion) error {
	select {
	case <-q.closed:
		return snes.ErrDeviceDisconnected
	case q.cmds <- cmd:
		return nil
	}
}

type testCommand func() error

func (c testCommand) Execute(snes.Queue, snes.KeepAlive) error { return c() }

func (q *testQueue) MakeReadCommands(reqs []snes.Read, complete snes.Completion) snes.CommandSequence {
	return snes.CommandSequence{{
		Command: testCommand(func() error {
			for _, r := range reqs {
				if r.Completion != nil {
					r.Completion(snes.Response{Address: r.Address, Size: r.Size, Data: make([]byte, r.Size), Extra: r.Extra})
				}
			}
			return nil
		}),
		Completion: complete,
	}}
}

func (q *testQueue) MakeWriteCommands(reqs []snes.Write, complete snes.Completion) snes.CommandSequence {
	return snes.CommandSequence{{
		Command: testCommand(func() error {
			for _, r := range reqs {
				if r.Completion != nil {
					r.Completion(snes.Response{IsWrite: true, Address: r.Address, Size: r.Size, Data: r.Data, Extra: r.Extra})
				}
			}
			return nil
		}),
		Completion: complete,
	}}
}

func (q *testQueue) IsTerminalError(error) bool { return false }

// the fake game, for ROMs titled "ENGINETEST":

const testGameName = "ENGINETEST"

type testFactory struct{}

func (testFactory) IsROMSupported(rom *snes.ROM) (bool, string) {
	if string(rom.Header.Title[:len(testGameName)]) != testGameName {
		return false, "not a test ROM"
	}
	return true, ""
}
func (testFactory) CanPlay(*snes.ROM) (bool, string)    { return true, "" }
func (testFactory) Patcher(rom *snes.ROM) games.Patcher { return testPatcher{rom} }
func (testFactory) NewGame(rom *snes.ROM) games.Game    { return &testGame{stopped: make(chan struct{})} }

// testPatcher fails to patch a ROM titled testBadPatchTitle:
type testPatcher struct{ rom *snes.ROM }

const testBadPatchTitle = testGameName + " BADPATCH"

func (p testPatcher) Patch() error {
	if string(p.rom.Header.Title[:len(testBadPatchTitle)]) == testBadPatchTitle {
		return fmt.Errorf("no room for the patch")
	}
	return nil
}

type testGame struct {
	lock       sync.Mutex
	queue      snes.Queue
	playerName string
	debugMode  bool
	stopOnce   sync.Once
	stopped    chan struct{}

	// a setting kept in the game's configuration:
	Setting string `json:"setting"`
}

func (g *testGame) LocalSyncablePlayer() games.SyncablePlayer     { return nil }
func (g *testGame) RemoteSyncablePlayers() []games.SyncablePlayer { return nil }
func (g *testGame) PushNotification(string)                       {}
func (g *testGame) Name() string                                  { return testGameName }
func (g *testGame) ProvideConfigurationSystem(interfaces.ConfigurationSystem) {
}
func (g *testGame) LoadConfiguration(config json.RawMessage) { _ = json.Unmarshal(config, g) }
func (g *testGame) ConfigurationModel() interface{}          { return g }
func (g *testGame) ProvideQueue(queue snes.Queue) {
	g.lock.Lock()
	defer g.lock.Unlock()
	g.queue = queue
}
func (g *testGame) getQueue() snes.Queue {
	g.lock.Lock()
	defer g.lock.Unlock()
	return g.queue
}
func (g *testGame) ProvideClient(games.Client) {}
func (g *testGame) ProvideViewModelContainer(container interfaces.ViewModelContainer) {
	container.NotifyView("game", map[string]interface{}{"isCreated": true})
}
func (g *testGame) Notify(key string, value interface{}) {
	g.lock.Lock()
	defer g.lock.Unlock()
	switch key {
	case "playerName":
		g.playerName = value.(string)
	case "debugMode":
		g.debugMode = value.(bool)
	}
}
func (g *testGame) getDebugMode() bool {
	g.lock.Lock()
	defer g.lock.Unlock()
	return g.debugMode
}
func (g *testGame) getPlayerName() string {
	g.lock.Lock()
	defer g.lock.Unlock()
	return g.playerName
}
func (g *testGame) Title() string            { return testGameName }
func (g *testGame) Description() string      { return testGameName }
func (g *testGame) IsRunning() bool          { return true }
func (g *testGame) Stopped() <-chan struct{} { return g.stopped }
func (g *testGame) Reset()                   {}
func (g *testGame) Start()                   {}
func (g *testGame) Stop()                    { g.stopOnce.Do(func() { close(g.stopped) }) }

func init() {
	snes.Register(testDriverName, theTestDriver)
	games.Register(testGameName, testFactory{})
}

// testROM returns the contents of a ROM the fake game plays.
func testROM() []byte {
	return testROMTitled(testGameName)
}

// testROMTitled returns the contents of a ROM with the given title.
func testROMTitled(title string) []byte {
	b := make([]byte, 0x10000)
	copy(b[0x7FC0:], title)
	return b
}

// command executes a command of the root with JSON arguments, or binary data for a []byte.
func command(t *testing.T, r *Root, view, cmd string, args interface{}) {
	t.Helper()
	ce, err := r.CommandFor(view, cmd)
	if err != nil {
		t.Fatalf("%s.%s: %v", view, cmd, err)
	}
	if data, ok := args.([]byte); ok {
		err = ce.Execute(data)
	} else {
		a := ce.CreateArgs()
		if a != nil {
			b, _ := json.Marshal(args)
			if err = json.Unmarshal(b, a); err != nil {
				t.Fatalf("%s.%s: args: %v", view, cmd, err)
			}
		}
		err = ce.Execute(a)
	}
	if err != nil {
		t.Fatalf("%s.%s: %v", view, cmd, err)
	}
}

func connectArgs(device string) interface{} {
	return map[string]interface{}{
		"driver": testDriverName,
		"device": map[string]string{"id": device, "displayName": "Test " + device},
	}
}

func sessionGame(t *testing.T, s *Session) *testGame {
	t.Helper()
	g, ok := s.getGame().(*testGame)
	if !ok {
		t.Fatalf("player %s: no game", s.id)
	}
	return g
}

// waitFor polls until cond holds, failing after a few seconds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestConfigUpgrade(t *testing.T) {
	const v1 = `{
  "snes": {"driver": "fxpakpro", "device": "/dev/cu.usbmodem1"},
  "rom": {"name": "z3.sfc", "filename": "", "folder": "o2"},
  "server": {"hostName": "alttp.online", "groupName": "g", "password": "pw", "team": 1, "playerName": "alice"},
  "games": {"ALTTP": {"syncItems": true}}
}`
	var c Config
	if err := json.Unmarshal([]byte(v1), &c); err != nil {
		t.Fatal(err)
	}
	c.upgrade()

	if c.Version != 2 || len(c.Sessions) != 1 {
		t.Fatalf("upgraded to version %d with %d sessions, want version 2 with 1", c.Version, len(c.Sessions))
	}
	s := c.Sessions[0]
	if s.SNES.Device != "/dev/cu.usbmodem1" || s.Server.PlayerName != "alice" || s.Server.Team != 1 {
		t.Errorf("player 1 = %+v %+v", s.SNES, s.Server)
	}
	if string(s.Games["ALTTP"]) != `{"syncItems": true}` {
		t.Errorf("player 1 games = %s", s.Games["ALTTP"])
	}
	if s.Server.HostName != "alttp.online" || s.Server.GroupName != "g" || s.Server.Password != "pw" {
		t.Errorf("player 1 server = %+v", s.Server)
	}
	if c.Shared.ROM.Name != "z3.sfc" {
		t.Errorf("shared rom = %+v", c.Shared.ROM)
	}

	// the version 1 fields written back are the same as those read:
	c.fillVersion1()
	if *c.Server != (ServerConfiguration{HostName: "alttp.online", GroupName: "g", Password: "pw", Team: 1, PlayerName: "alice"}) {
		t.Errorf("version 1 server = %+v", *c.Server)
	}
	if c.SNES.Device != "/dev/cu.usbmodem1" || c.ROM.Name != "z3.sfc" {
		t.Errorf("version 1 snes = %+v rom = %+v", c.SNES, c.ROM)
	}
}

func TestTwoLocalPlayers(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	r := NewRoot()
	// a save this root makes after the test, when player 2's SNES finishes closing, must not overwrite the next test's
	// config.json:
	r.SetConfigName("two")
	r.Init()
	if n := len(r.Sessions()); n != 1 {
		t.Fatalf("%d sessions without a configuration, want 1", n)
	}
	command(t, r, "sessions", "add", nil)
	sessions := r.Sessions()
	if len(sessions) != 2 || sessions[0].id != "1" || sessions[1].id != "2" {
		t.Fatalf("sessions after adding one: %d", len(sessions))
	}
	p1, p2 := sessions[0], sessions[1]

	// a view name without a prefix is the first player's:
	if s, name, _ := r.sessionFor("snes"); s != p1 || name != "snes" {
		t.Errorf("view 'snes' is player %s's '%s'", s.id, name)
	}
	if s, name, _ := r.sessionFor("p/2/game/players"); s != p2 || name != "game/players" {
		t.Errorf("view 'p/2/game/players' is player %s's '%s'", s.id, name)
	}

	// player 2 can't open the device player 1 is connected to, and sees it in use:
	command(t, r, "p/1/snes", "connect", connectArgs("a"))
	command(t, r, "p/2/snes", "connect", connectArgs("a"))
	if !p1.IsConnected() || p2.IsConnected() {
		t.Fatalf("connected: player 1 %v, player 2 %v; want only player 1", p1.IsConnected(), p2.IsConnected())
	}
	p2.snesViewModel.Update()
	if inUse := p2.snesViewModel.FindNamedDriver(testDriverName).DevicesInUse; inUse["a"] != "1" || len(inUse) != 1 {
		t.Errorf("player 2's devices in use = %v, want a by player 1", inUse)
	}
	command(t, r, "p/2/snes", "connect", connectArgs("b"))
	if !p2.IsConnected() {
		t.Fatalf("player 2 did not connect to device b")
	}

	// each player's own group and name:
	command(t, r, "p/1/server", "setField", map[string]string{"groupName": "together"})
	command(t, r, "p/2/server", "setField", map[string]string{"groupName": "apart"})
	command(t, r, "p/1/server", "setField", map[string]string{"playerName": "alice"})
	command(t, r, "p/2/server", "setField", map[string]string{"playerName": "bob"})
	if g1, g2 := p1.serverViewModel.GroupName, p2.serverViewModel.GroupName; g1 != "together" || g2 != "apart" {
		t.Errorf("groups = %q, %q; want each player's own", g1, g2)
	}
	if p1.serverViewModel.PlayerName != "alice" || p2.serverViewModel.PlayerName != "bob" {
		t.Errorf("player names = %q, %q", p1.serverViewModel.PlayerName, p2.serverViewModel.PlayerName)
	}

	// one ROM makes a game for each player, with their own SNES:
	command(t, r, "p/2/rom", "name", map[string]string{"name": "test.sfc"})
	command(t, r, "p/2/rom", "data", testROM())
	g1, g2 := sessionGame(t, p1), sessionGame(t, p2)
	if g1 == g2 {
		t.Fatalf("the players share a game")
	}
	if g1.getQueue() != theTestDriver.queue("a") || g2.getQueue() != theTestDriver.queue("b") {
		t.Errorf("the games don't have their players' SNES")
	}
	if g1.getPlayerName() != "alice" || g2.getPlayerName() != "bob" {
		t.Errorf("game player names = %q, %q", g1.getPlayerName(), g2.getPlayerName())
	}

	// each player connects to the server on their own:
	server, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	command(t, r, "p/1/server", "setField", map[string]string{"hostName": server.LocalAddr().String()})
	command(t, r, "p/1/server", "connect", nil)
	if !p1.client.IsConnected() || p2.client.IsConnected() {
		t.Errorf("connected to the server: player 1 %v, player 2 %v; want only player 1", p1.client.IsConnected(), p2.client.IsConnected())
	}
	command(t, r, "p/1/server", "disconnect", nil)
	if p1.client.IsConnected() {
		t.Errorf("player 1 is still connected to the server")
	}

	// debug mode is every player's:
	command(t, r, "debug", "setField", map[string]bool{"debugMode": true})
	if !g1.getDebugMode() || !g2.getDebugMode() {
		t.Errorf("debug mode: player 1 %v, player 2 %v; want both on", g1.getDebugMode(), g2.getDebugMode())
	}
	if _, ok := r.GetViewModel("p/2/game"); !ok {
		t.Errorf("no view model p/2/game")
	}
	g2.Setting = "two"
	r.SaveConfiguration()

	// the configuration keeps both players, and the first one as version 1 too:
	b, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".o2", "config-two.json"))
	if err != nil {
		t.Fatal(err)
	}
	var c Config
	if err = json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	if c.Version != 2 || len(c.Sessions) != 2 {
		t.Fatalf("saved version %d with %d sessions:\n%s", c.Version, len(c.Sessions), b)
	}
	if c.Sessions[0].SNES.Device != "a" || c.Sessions[1].SNES.Device != "b" || c.Sessions[1].Server.PlayerName != "bob" ||
		c.Sessions[0].Server.GroupName != "together" || c.Sessions[1].Server.GroupName != "apart" {
		t.Errorf("saved sessions:\n%s", b)
	}
	if c.Shared.DebugMode == nil || !*c.Shared.DebugMode {
		t.Errorf("saved debug mode:\n%s", b)
	}
	if c.SNES.Device != "a" || c.Server.PlayerName != "alice" || c.Server.GroupName != "together" || c.ROM.Name != "test.sfc" {
		t.Errorf("saved version 1 fields:\n%s", b)
	}

	// removing player 2 closes their SNES and drops their view models; the last player stays:
	command(t, r, "sessions", "remove", map[string]string{"id": "2"})
	waitFor(t, "device b to close", theTestDriver.queue("b").isClosed)
	if n := len(r.Sessions()); n != 1 {
		t.Fatalf("%d sessions after removing one, want 1", n)
	}
	if _, ok := r.GetViewModel("p/2/snes"); ok {
		t.Errorf("player 2's view models are still there")
	}
	if err = r.RemoveSession("1"); err == nil {
		t.Errorf("removed the last player")
	}
	if theTestDriver.queue("a").isClosed() {
		t.Errorf("player 1's device closed")
	}
}

func TestLoadTwoLocalPlayers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".o2", "roms"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".o2", "roms", "test.sfc"), testROM(), 0644); err != nil {
		t.Fatal(err)
	}
	const config = `{
  "version": 2,
  "shared": {"rom": {"name": "test.sfc"}, "server": {"hostName": "localhost", "groupName": "g", "password": ""}},
  "sessions": [
    {"snes": {"driver": "enginetest", "device": "a"}, "server": {"playerName": "alice"}, "games": {"ENGINETEST": {"setting": "one", "debugMode": true}}},
    {"snes": {"driver": "enginetest", "device": "b"}, "server": {"playerName": "bob", "hostName": "elsewhere", "groupName": "h"}, "games": {"ENGINETEST": {"setting": "two"}}}
  ]
}`
	if err := os.WriteFile(filepath.Join(home, ".o2", "config.json"), []byte(config), 0644); err != nil {
		t.Fatal(err)
	}

	r := NewRoot()
	r.Init()
	sessions := r.Sessions()
	if len(sessions) != 2 {
		t.Fatalf("loaded %d sessions, want 2", len(sessions))
	}
	for i, want := range []struct{ device, name, setting string }{{"a", "alice", "one"}, {"b", "bob", "two"}} {
		s := sessions[i]
		if _, device, ok := s.connectedDevice(); !ok || device != want.device {
			t.Errorf("player %s: device %q, want %q", s.id, device, want.device)
		}
		g := sessionGame(t, s)
		if g.Setting != want.setting || g.getPlayerName() != want.name {
			t.Errorf("player %s: game setting %q name %q, want %q %q", s.id, g.Setting, g.getPlayerName(), want.setting, want.name)
		}
	}
	// a player saved without a server of their own takes the one that was shared:
	for i, want := range []struct{ host, group string }{{"localhost", "g"}, {"elsewhere", "h"}} {
		if host, group, _ := sessions[i].serverViewModel.settings(); host != want.host || group != want.group {
			t.Errorf("player %s: server %q, group %q; want %q, %q", sessions[i].id, host, group, want.host, want.group)
		}
	}
	// debug mode, which was the first player's game setting, is now everyone's:
	if !r.DebugMode() || !sessionGame(t, sessions[1]).getDebugMode() {
		t.Errorf("debug mode %v, player 2's game %v; want both on", r.DebugMode(), sessionGame(t, sessions[1]).getDebugMode())
	}
}

// TestROMErrorsNotified checks that the errors of loading and patching a ROM are in every player's notification
// history, with or without a game.
func TestROMErrorsNotified(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	r := NewRoot()
	r.SetConfigName("romerrors")
	r.Init()
	command(t, r, "sessions", "add", nil)
	sessions := r.Sessions()

	last := func(s *Session) string {
		v, _ := s.GetViewModel(NotificationHistoryView)
		h, _ := v.([]TimestampedNotification)
		if len(h) == 0 {
			return ""
		}
		return h[len(h)-1].Message
	}
	expect := func(when, want string) {
		t.Helper()
		for _, s := range sessions {
			if m := last(s); !strings.Contains(m, want) {
				t.Errorf("%s: player %s's last notification %q; want one with %q", when, s.id, m, want)
			}
		}
	}

	command(t, r, "p/1/rom", "name", map[string]string{"name": "other.sfc"})
	command(t, r, "p/1/rom", "data", testROMTitled("OTHER GAME"))
	expect("unsupported ROM", "could not load ROM 'other.sfc': it is not a ROM of a supported game: not a test ROM")

	command(t, r, "p/1/rom", "name", map[string]string{"name": "bad.sfc"})
	command(t, r, "p/1/rom", "data", testROMTitled(testBadPatchTitle))
	expect("patch failure without a game", "could not patch ROM 'bad.sfc': no room for the patch")

	// with a game, the next failure goes to the same history:
	command(t, r, "p/1/rom", "name", map[string]string{"name": "test.sfc"})
	command(t, r, "p/1/rom", "data", testROM())
	sessionGame(t, sessions[0])
	command(t, r, "p/1/rom", "name", map[string]string{"name": "bad2.sfc"})
	command(t, r, "p/1/rom", "data", testROMTitled(testBadPatchTitle))
	expect("patch failure with a game", "could not patch ROM 'bad2.sfc': no room for the patch")
}
