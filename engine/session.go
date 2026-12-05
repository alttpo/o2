package engine

import (
	"encoding/json"
	"fmt"
	"log"
	"net"
	"o2/client"
	"o2/games"
	"o2/snes"
	"o2/util"
	"sync"
	"sync/atomic"
	"time"
)

// Session is one local player: a SNES device, a connection to the server as a player of its own, and a game. Its view
// models are named "p/<id>/<view>" in the root.
type Session struct {
	root   *Root
	id     string
	prefix string
	// logs lines tagged "[p<id>]":
	logger *log.Logger

	driverDevice snes.NamedDriverDevicePair
	dev          snes.Queue
	devLock      sync.Mutex
	// held while the session handles its SNES being disconnected:
	disconnectLock sync.Mutex

	// set once the session is removed; it no longer sends view models then:
	closed atomic.Bool

	gameLock sync.Mutex
	game     games.Game
	client   *client.Client

	// each game's configuration, by game name, as last loaded or saved:
	gamesConfig map[string]json.RawMessage

	snesViewModel   *SNESViewModel
	romViewModel    *ROMViewModel
	serverViewModel *ServerViewModel
}

func newSession(root *Root, id string) *Session {
	s := &Session{
		root:        root,
		id:          id,
		prefix:      sessionViewPrefix + id + "/",
		logger:      log.New(logWriter{}, "[p"+id+"] ", log.Flags()|log.Lmsgprefix),
		client:      client.NewNamedClient("client p" + id),
		gamesConfig: make(map[string]json.RawMessage),
	}

	s.snesViewModel = NewSNESViewModel(s)
	s.romViewModel = NewROMViewModel(s)
	s.serverViewModel = NewServerViewModel(s)

	// the connection to the server also closes on network errors (e.g. a network change), not only from the UI:
	s.client.SetOnDisconnected(func() { go s.serverViewModel.Disconnected() })

	root.SetViewModel(s.prefix+"status", "Not connected")
	root.SetViewModel(s.prefix+"snes", s.snesViewModel)
	root.SetViewModel(s.prefix+"rom", s.romViewModel)
	root.SetViewModel(s.prefix+"server", s.serverViewModel)

	return s
}

// ID is the session's id, "1" for the first one.
func (s *Session) ID() string { return s.id }

// logf logs a message tagged with the session.
func (s *Session) logf(format string, args ...interface{}) {
	s.logger.Printf(format, args...)
}

// logWriter writes to wherever the standard logger writes at the time, which main sets once it has opened the log
// file; a session's logger writes through it.
type logWriter struct{}

func (logWriter) Write(p []byte) (int, error) { return log.Writer().Write(p) }

func (s *Session) getGame() games.Game {
	s.gameLock.Lock()
	defer s.gameLock.Unlock()
	return s.game
}

// ViewModelContainer for the session's game and view models, which name their views without the session's prefix:

func (s *Session) NotifyView(view string, viewModel interface{}) {
	if s.closed.Load() {
		return
	}
	s.root.NotifyView(s.prefix+view, viewModel)
}

func (s *Session) SetViewModel(view string, viewModel interface{}) {
	if s.closed.Load() {
		return
	}
	s.root.SetViewModel(s.prefix+view, viewModel)
}

func (s *Session) GetViewModel(view string) (interface{}, bool) {
	return s.root.GetViewModel(s.prefix + view)
}

func (s *Session) NotifyViewOf(view string, model interface{}) {
	if s.closed.Load() {
		return
	}
	s.root.NotifyViewOf(s.prefix+view, model)
}

// UpdateAndNotifyView updates and sends every view model; a change to one session may show in the others' (e.g. a
// device in use), so all of them are.
func (s *Session) UpdateAndNotifyView() {
	s.root.UpdateAndNotifyView()
}

// ConfigurationSystem for the game:

func (s *Session) LoadConfiguration() bool { return s.root.LoadConfiguration() }
func (s *Session) SaveConfiguration() bool { return s.root.SaveConfiguration() }

func (s *Session) loadConfiguration(config *SessionConfiguration) {
	if config.Games != nil {
		s.gameLock.Lock()
		for name, c := range config.Games {
			s.gamesConfig[name] = c
		}
		s.gameLock.Unlock()
	}
	s.serverViewModel.LoadConfiguration(config.Server)
	s.snesViewModel.LoadConfiguration(config.SNES)
}

// saveConfiguration fills config with the session's settings, keeping the configuration of the games in config.Games
// that are not running.
func (s *Session) saveConfiguration(config *SessionConfiguration) bool {
	config.SNES = new(SNESConfiguration)
	config.Server = new(ServerConfiguration)
	s.snesViewModel.SaveConfiguration(config.SNES)
	s.serverViewModel.SaveConfiguration(config.Server)

	s.gameLock.Lock()
	defer s.gameLock.Unlock()

	if game := s.game; game != nil {
		gameName := game.Name()
		// gameConfig must be json.Marshal-able:
		gameConfig := game.ConfigurationModel()
		marshaled, err := json.MarshalIndent(gameConfig, "    ", "  ")
		if err != nil {
			s.logf("session: saveConfiguration: could not json marshal game '%s' configuration: %v\n", gameName, err)
			return false
		}
		// override named game configuration; keep other games' configuration as-is:
		s.gamesConfig[gameName] = marshaled
		s.logf("session: saveConfiguration: %s: %s\n", gameName, marshaled)
	}

	games := make(map[string]json.RawMessage, len(config.Games)+len(s.gamesConfig))
	for name, c := range config.Games {
		games[name] = c
	}
	for name, c := range s.gamesConfig {
		games[name] = c
	}
	config.Games = games
	return true
}

func (s *Session) setStatus(msg string) {
	s.logf("notify: %s\n", msg)
	s.SetViewModel("status", msg)
}

// notifyError shows msg in the session's status and in its notification history, which the web UI shows with or
// without a game.
func (s *Session) notifyError(msg string) {
	s.setStatus(msg)
	if s.closed.Load() {
		return
	}
	AppendNotification(s, ClientTimestamp(time.Now()), msg)
}

// createGame stops the session's game, if any, and starts a new one with the patched ROM.
func (s *Session) createGame(rom *snes.ROM, factory games.Factory, unpatched []byte) {
	defer s.UpdateAndNotifyView()

	s.gameLock.Lock()
	if old := s.game; old != nil {
		// the old game's watcher below then leaves the "game" view model to the new game:
		s.game = nil
		s.gameLock.Unlock()
		s.logf("session: createGame: stop game\n")
		old.Stop()
		s.gameLock.Lock()
	}

	s.logf("session: createGame: create new game\n")
	game := factory.NewGame(rom)
	gameConfig, hasConfig := s.gamesConfig[game.Name()]
	s.gameLock.Unlock()

	// provide the game with its deps:
	s.devLock.Lock()
	game.ProvideQueue(s.dev)
	s.devLock.Unlock()
	game.ProvideClient(s.client)
	if l, ok := game.(games.LoggerUser); ok {
		l.ProvideLogger(s.logger)
	}
	// intercept the view notifier to let us cache viewModel updates from the game:
	// game will notify us of its viewModel on Start()/Reset():
	game.ProvideViewModelContainer(s)
	game.ProvideConfigurationSystem(s)
	if u, ok := game.(games.UnpatchedROMUser); ok && unpatched != nil {
		u.ProvideUnpatchedROM(append([]byte(nil), unpatched...))
	}
	if u, ok := game.(games.LocalPeersUser); ok && s.root != nil {
		u.ProvideLocalPeers(s.root.Games)
	}

	// initialize the game state:
	game.Reset()

	// load configuration:
	if hasConfig {
		s.logf("session: createGame: %s: %s\n", game.Name(), gameConfig)
		game.LoadConfiguration(gameConfig)
	}
	// debug mode is every player's, whatever the game's configuration says:
	game.Notify("debugMode", s.root.DebugMode())

	// only now let others (view model updates, the old game's watcher) see the game: before its Reset it has no local
	// player, and the server view model's Notify("team") panicked on it:
	s.gameLock.Lock()
	if s.closed.Load() {
		// closed while the game was set up; it never starts (Stop would wait for a loop that never ran):
		s.gameLock.Unlock()
		return
	}
	s.game = game
	s.gameLock.Unlock()

	go func() {
		defer func() {
			if err := recover(); err != nil {
				util.LogPanic(err)
			}
		}()

		// wait until the game is stopped:
		<-game.Stopped()
		s.gameLock.Lock()
		current := s.game == game
		if current {
			s.game = nil
		}
		s.gameLock.Unlock()
		if current {
			s.root.deleteViewModel(s.prefix + "game")
			s.UpdateAndNotifyView()
		}
	}()

	// start the game instance:
	s.logf("session: createGame: start game\n")
	game.Start()
}

// SNES:

func (s *Session) IsConnected() bool {
	s.devLock.Lock()
	defer s.devLock.Unlock()
	return s.dev != nil
}

func (s *Session) IsConnectedToDriver(driver snes.NamedDriver) bool {
	s.devLock.Lock()
	defer s.devLock.Unlock()
	if s.dev == nil {
		return false
	}

	return s.driverDevice.NamedDriver == driver
}

// connectedDevice returns the driver name and the device id the session is connected to.
func (s *Session) connectedDevice() (driver, device string, ok bool) {
	s.devLock.Lock()
	defer s.devLock.Unlock()
	if s.dev == nil || s.driverDevice.Device == nil {
		return "", "", false
	}
	return s.driverDevice.NamedDriver.Name, s.driverDevice.Device.GetId(), true
}

// deviceHolder returns the session other than s that is connected to the device, or nil.
func (s *Session) deviceHolder(driver, device string) *Session {
	for _, o := range s.root.Sessions() {
		if o == s {
			continue
		}
		if d, id, ok := o.connectedDevice(); ok && d == driver && id == device {
			return o
		}
	}
	return nil
}

func (s *Session) SNESConnected(pair snes.NamedDriverDevicePair) {
	defer func() {
		s.UpdateAndNotifyView()
		s.SaveConfiguration()
	}()

	// one session at a time opens a device, so that two sessions can't open the same one:
	s.root.connectLock.Lock()
	defer s.root.connectLock.Unlock()

	s.devLock.Lock()
	unchanged := pair == s.driverDevice && s.dev != nil
	s.devLock.Unlock()
	if unchanged {
		return
	}

	if o := s.deviceHolder(pair.NamedDriver.Name, pair.Device.GetId()); o != nil {
		s.logf("session: snesconnected: driver='%s', device='%s' is in use by player %s\n", pair.NamedDriver.Name, pair.Device.GetId(), o.id)
		s.setStatus(fmt.Sprintf("The SNES is in use by player %s", o.id))
		return
	}

	s.logf("session: snesconnected: open: driver='%s', device='%s'\n", pair.NamedDriver.Name, pair.Device.GetId())
	dev, err := pair.NamedDriver.Driver.Open(pair.Device)
	if err != nil {
		s.logf("session: snesconnected: open: %v\n", err)
		s.setStatus("Could not connect to the SNES")
		s.devLock.Lock()
		s.dev = nil
		s.driverDevice = snes.NamedDriverDevicePair{}
		s.devLock.Unlock()
		return
	}

	s.devLock.Lock()
	s.dev = dev
	s.driverDevice = pair
	s.devLock.Unlock()

	if game := s.getGame(); game != nil {
		// inform the game of the new device:
		game.ProvideQueue(dev)
	}

	go func() {
		defer func() {
			if err := recover(); err != nil {
				util.LogPanic(err)
			}
		}()

		// wait for the SNES to be closed:
		<-dev.Closed()
		s.logf("session: snesconnected: closed: driver='%s', device='%s'\n", pair.NamedDriver.Name, pair.Device.GetId())
		s.SNESDisconnected()
	}()

	s.setStatus("Connected to SNES")
}

func (s *Session) SNESDisconnect() {
	s.logf("session: snes disconnect\n")
	s.devLock.Lock()
	dev := s.dev
	s.devLock.Unlock()
	if dev != nil {
		dev.Close()
	}
}

func (s *Session) SNESDisconnected() {
	// one disconnect at a time; devLock only guards the fields, since the view models read them:
	s.disconnectLock.Lock()
	defer s.disconnectLock.Unlock()

	s.devLock.Lock()
	dev, lastDev := s.dev, s.driverDevice
	s.dev = nil
	s.driverDevice = snes.NamedDriverDevicePair{}
	s.devLock.Unlock()

	if game := s.getGame(); game != nil {
		game.ProvideQueue(nil)
	}
	if dev == nil {
		return
	}

	defer func() {
		s.UpdateAndNotifyView()
		s.SaveConfiguration()
	}()

	// enqueue the close operation:
	snesClosed := dev.Closed()
	s.logf("session: snesdisconnected: closing driver='%s', device='%s'\n", lastDev.NamedDriver.Name, lastDev.Device.GetId())
	err := dev.Enqueue(snes.CommandWithCompletion{
		Command: &snes.CloseCommand{},
	})

	s.setStatus("Disconnecting from SNES...")
	s.UpdateAndNotifyView()

	if err != nil {
		s.logf("session: snesdisconnected: enqueue closecommand: %v\n", err)
		return
	}

	// wait until snes is closed:
	<-snesClosed
	s.logf("session: snesdisconnected: closed device '%s'\n", lastDev.Device.GetDisplayName())

	s.setStatus("Disconnected from SNES")
}

// Server:

// connectServer connects the session's client to its server and joins its group.
func (s *Session) connectServer() error {
	if s.client.IsConnected() {
		return nil
	}

	hostName, groupName, password := s.serverViewModel.settings()

	host, port, err := net.SplitHostPort(hostName)
	if err != nil {
		if addrError, ok := err.(*net.AddrError); ok {
			if addrError.Err == "missing port in address" {
				host = hostName
				port = defaultServerPort
			}
		} else {
			return err
		}
	}

	hostPort := net.JoinHostPort(host, port)
	addr, err := net.ResolveUDPAddr("udp", hostPort)
	if err != nil {
		s.logf("session: connect to server: %v\n", err)
		return err
	}

	err = s.client.Connect(addr)
	s.serverViewModel.MarkDirty()
	if err != nil {
		s.logf("session: connect to server: %v\n", err)
		return nil
	}

	s.logf("client: set group '%s'\n", groupName)
	s.client.SetGroup(groupName)
	s.client.SetPassword(password)
	s.client.SetSpectator(s.serverViewModel.Spectator)

	s.client.SetHostName(hostName)

	return nil
}

func (s *Session) disconnectServer() {
	s.client.Disconnect()
	s.serverViewModel.MarkDirty()
}

// serverSettingsChanged passes on the session's group or password, where not nil, to the session's client.
func (s *Session) serverSettingsChanged(groupName, password *string) {
	if groupName != nil {
		s.client.SetGroup(*groupName)
	}
	if password != nil {
		s.client.SetPassword(*password)
	}
	s.serverViewModel.MarkDirty()
}

// close stops the game, leaves the server and closes the SNES of a session being removed.
func (s *Session) close() {
	s.logf("session: closing\n")
	s.closed.Store(true)
	s.gameLock.Lock()
	game := s.game
	s.game = nil
	s.gameLock.Unlock()
	if game != nil {
		game.Stop()
	}
	s.disconnectServer()
	s.SNESDisconnect()
}
