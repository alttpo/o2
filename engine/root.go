package engine

import (
	"encoding/json"
	"fmt"
	"log"
	"o2/games"
	"o2/interfaces"
	"o2/snes"
	"o2/util"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// sessionViewPrefix starts the view names of a session's view models: "p/2/snes" is the "snes" view of session 2.
const sessionViewPrefix = "p/"

// Root is the engine of the o2 process: it detects SNES devices, holds the ROM and the debug mode that every local
// player shares, loads and saves the configuration, and runs a Session for each local player. Each session connects to
// a server of its own.
//
// View models of the root have plain names ("o2", "sessions", "debug"); those of a session are prefixed with "p/<id>/". A view
// name without a prefix that isn't one of the root's (e.g. "snes" or "game") is taken for the first session's, so
// that the debug page and anything else written for a single player keep working.
type Root struct {
	// dependency that notifies view of updated view model:
	viewNotifier interfaces.ViewNotifier

	// every view model, of the root and of all sessions, by view name:
	viewModels     map[string]interface{}
	viewModelsLock sync.Mutex
	// held while the view models are updated: commands, the SNES and the server's disconnect callbacks update them
	// from their own goroutines, and the view models' Update methods aren't safe to run at the same time:
	updateLock sync.Mutex

	sessionsLock  sync.Mutex
	sessions      []*Session
	lastSessionID int

	sessionsViewModel *SessionsViewModel

	devices *DeviceDetector
	// held while a session opens a device, so two sessions can't open the same one:
	connectLock sync.Mutex

	// the ROM shared by all sessions:
	romLock              sync.Mutex
	unpatchedRomContents []byte
	// the patched ROM the sessions' games were created with:
	rom     *snes.ROM
	factory games.Factory
	// the original filename of the ROM whose contents are provided next, and where the Boot command stores the ROM on
	// the device:
	romName     string
	romFolder   string
	romFilename string

	// debug mode, shared by all sessions:
	debugLock      sync.Mutex
	debugMode      bool
	debugViewModel *DebugViewModel

	configLock      sync.Mutex
	config          Config
	configName      string
	isLoadingConfig bool
}

func NewRoot() *Root {
	r := &Root{
		viewModels: make(map[string]interface{}),
	}
	r.devices = NewDeviceDetector(r)
	r.sessionsViewModel = NewSessionsViewModel(r)
	r.viewModels["sessions"] = r.sessionsViewModel
	r.debugViewModel = NewDebugViewModel(r)
	r.viewModels[debugView] = r.debugViewModel
	return r
}

// Init detects the SNES devices and loads the configuration, which creates the sessions; there is always at least one.
func (r *Root) Init() {
	r.devices.Init()

	if !r.LoadConfiguration() {
		r.ensureSessions(1)
		r.UpdateAndNotifyView()
	}
}

// Sessions returns the sessions in order.
func (r *Root) Sessions() []*Session {
	r.sessionsLock.Lock()
	defer r.sessionsLock.Unlock()
	return append([]*Session(nil), r.sessions...)
}

// Games returns the games of the sessions that have one, in the sessions' order.
func (r *Root) Games() []games.Game {
	var gs []games.Game
	for _, s := range r.Sessions() {
		if g := s.getGame(); g != nil {
			gs = append(gs, g)
		}
	}
	return gs
}

// Session finds a session by its id.
func (r *Root) Session(id string) *Session {
	for _, s := range r.Sessions() {
		if s.id == id {
			return s
		}
	}
	return nil
}

// ensureSessions adds sessions until there are n.
func (r *Root) ensureSessions(n int) {
	for len(r.Sessions()) < n {
		r.addSession(nil)
	}
}

// addSession creates a session, with the given configuration if not nil, and creates its game if a ROM is loaded.
func (r *Root) addSession(config *SessionConfiguration) *Session {
	r.sessionsLock.Lock()
	r.lastSessionID++
	s := newSession(r, strconv.Itoa(r.lastSessionID))
	r.sessions = append(r.sessions, s)
	r.sessionsLock.Unlock()

	s.logf("session: added\n")
	if config != nil {
		s.loadConfiguration(config)
	}
	return s
}

// AddSession adds a local player, which starts with the first player's game settings and server, group and password;
// it connects to the server on its own.
func (r *Root) AddSession() *Session {
	var config *SessionConfiguration
	if sessions := r.Sessions(); len(sessions) > 0 {
		first := &SessionConfiguration{}
		sessions[0].saveConfiguration(first)
		config = &SessionConfiguration{Games: first.Games}
		if first.Server != nil {
			config.Server = &ServerConfiguration{
				HostName:  first.Server.HostName,
				GroupName: first.Server.GroupName,
				Password:  first.Server.Password,
			}
		}
	}
	s := r.addSession(config)

	r.romLock.Lock()
	rom, factory, unpatched := r.rom, r.factory, r.unpatchedRomContents
	r.romLock.Unlock()
	if rom != nil {
		s.createGame(rom, factory, unpatched)
	}

	r.UpdateAndNotifyView()
	r.SaveConfiguration()
	return s
}

// RemoveSession removes a local player: its game stops, it leaves the group and its SNES is closed. The last
// session can't be removed.
func (r *Root) RemoveSession(id string) error {
	r.sessionsLock.Lock()
	if len(r.sessions) <= 1 {
		r.sessionsLock.Unlock()
		return fmt.Errorf("the last player can't be removed")
	}
	var s *Session
	for i, si := range r.sessions {
		if si.id == id {
			s = si
			r.sessions = append(r.sessions[:i:i], r.sessions[i+1:]...)
			break
		}
	}
	r.sessionsLock.Unlock()
	if s == nil {
		return fmt.Errorf("no player %s", id)
	}

	s.close()
	r.deleteViewModels(s.prefix)

	r.UpdateAndNotifyView()
	r.SaveConfiguration()
	return nil
}

// sessionFor finds the session of a view name and the view name within it: "p/2/game" is session 2's "game", and a
// name without the prefix is the first session's.
func (r *Root) sessionFor(view string) (*Session, string, bool) {
	if rest, ok := strings.CutPrefix(view, sessionViewPrefix); ok {
		id, name, ok := strings.Cut(rest, "/")
		if !ok {
			return nil, "", false
		}
		s := r.Session(id)
		return s, name, s != nil
	}
	sessions := r.Sessions()
	if len(sessions) == 0 {
		return nil, "", false
	}
	return sessions[0], view, true
}

// View models:

func (r *Root) GetViewModel(view string) (interface{}, bool) {
	r.viewModelsLock.Lock()
	defer r.viewModelsLock.Unlock()

	viewModel, ok := r.viewModels[view]
	return viewModel, ok
}

func (r *Root) SetViewModel(view string, viewModel interface{}) {
	r.viewModelsLock.Lock()
	defer r.viewModelsLock.Unlock()

	// cache the viewModel for new websocket connections so they get the updates on first connect:
	r.viewModels[view] = viewModel
}

func (r *Root) deleteViewModel(view string) {
	r.viewModelsLock.Lock()
	defer r.viewModelsLock.Unlock()
	delete(r.viewModels, view)
}

// deleteViewModels deletes every view model whose name starts with prefix.
func (r *Root) deleteViewModels(prefix string) {
	r.viewModelsLock.Lock()
	defer r.viewModelsLock.Unlock()
	for view := range r.viewModels {
		if strings.HasPrefix(view, prefix) {
			delete(r.viewModels, view)
		}
	}
}

func (r *Root) NotifyView(view string, model interface{}) {
	r.viewModelsLock.Lock()
	defer r.viewModelsLock.Unlock()

	// allow model to customize the instance to be stored as a view model:
	viewModel := model
	if viewModeler, ok := model.(interfaces.ViewModeler); ok {
		viewModel = viewModeler.ViewModel()
	}

	// cache the viewModel for new websocket connections so they get the updates on first connect:
	r.viewModels[view] = viewModel

	// notify downstream if applicable:
	vn := r.viewNotifier
	if vn == nil {
		return
	}
	vn.NotifyView(view, viewModel)
}

func (r *Root) ProvideViewNotifier(viewNotifier interfaces.ViewNotifier) {
	r.viewNotifier = viewNotifier
}

// snapshot copies the view models so they can be updated and sent without holding the lock.
func (r *Root) snapshot() map[string]interface{} {
	r.viewModelsLock.Lock()
	defer r.viewModelsLock.Unlock()
	m := make(map[string]interface{}, len(r.viewModels))
	for k, v := range r.viewModels {
		m[k] = v
	}
	return m
}

func (r *Root) NotifyViewTo(viewNotifier interfaces.ViewNotifier) {
	if viewNotifier == nil {
		return
	}

	// send all view models to this notifier regardless of dirty state:
	for view, model := range r.snapshot() {
		viewNotifier.NotifyView(view, model)
	}
}

// UpdateAndNotifyView updates all view models, of every session, and notifies the view of them.
func (r *Root) UpdateAndNotifyView() {
	r.updateLock.Lock()
	defer r.updateLock.Unlock()

	for view, model := range r.snapshot() {
		if i, ok := model.(interfaces.Updateable); ok {
			i.Update()
		}
		r.NotifyViewOf(view, model)
	}
}

func (r *Root) NotifyViewOf(view string, model interface{}) {
	dirtyable, isDirtyable := model.(interfaces.Dirtyable)
	if isDirtyable && !dirtyable.IsDirty() {
		return
	}

	r.NotifyView(view, model)

	if isDirtyable {
		dirtyable.ClearDirty()
	}
}

// CommandFor implements ViewCommandHandler: it finds the command of the root's view, or of a session's.
func (r *Root) CommandFor(view, command string) (ce interfaces.Command, err error) {
	var model interface{}
	if view == "sessions" {
		model = r.sessionsViewModel
	} else if view == debugView {
		model = r.debugViewModel
	} else {
		s, name, ok := r.sessionFor(view)
		if !ok {
			return nil, fmt.Errorf("view=%s,cmd=%s: no player found for view", view, command)
		}
		if model, ok = r.GetViewModel(s.prefix + name); !ok {
			return nil, fmt.Errorf("view=%s,cmd=%s: no view model found to handle command", view, command)
		}
	}

	commandHandler, ok := model.(interfaces.ViewModelCommandHandler)
	if !ok {
		return nil, fmt.Errorf("view=%s,cmd=%s: view model does not handle commands", view, command)
	}

	ce, err = commandHandler.CommandFor(command)
	if err != nil {
		err = fmt.Errorf("view=%s,cmd=%s: error from command handler: %w", view, command, err)
	}
	return
}

// ROM:

// ROMSelected patches the ROM the user selected and creates a game with it in every session.
func (r *Root) ROMSelected(rom *snes.ROM) error {
	defer r.UpdateAndNotifyView()

	// the user has selected a ROM file:
	log.Printf(`ROM selected
title:   '%s'
region:  %s (code %02X)
version: 1.%d
`,
		string(rom.Header.Title[:]),
		snes.RegionNames[rom.Header.DestinationCode],
		rom.Header.DestinationCode,
		rom.Header.MaskROMVersion)

	// determine if ROM is recognizable as a game we provide support for:
	allFactories := games.Factories()
	factories := make([]games.Factory, 0, len(allFactories))
	whyNots := make([]string, 0, len(allFactories))
	for _, f := range allFactories {
		if ok, whyNot := f.IsROMSupported(rom); !ok {
			whyNots = append(whyNots, whyNot)
			continue
		}
		factories = append(factories, f)
		break
	}

	if len(factories) == 0 {
		// unrecognized ROM
		r.notifyError(fmt.Sprintf("could not load ROM '%s': it is not a ROM of a supported game: %s", rom.Name, strings.Join(whyNots, "; ")))
		return nil
	} else if len(factories) > 1 {
		// more than one game type matches ROM
		// TODO: could loop through factories and filter by CanPlay
		r.notifyError(fmt.Sprintf("could not load ROM '%s': it matches more than one game provider", rom.Name))
		return nil
	}

	factory := factories[0]

	// check if the ROM is supported:
	ok, reason := factory.CanPlay(rom)
	if !ok {
		r.notifyError(fmt.Sprintf("could not load ROM '%s': ROM not supported: %s", rom.Name, reason))
		return nil
	}

	// make a backup copy of the unpatched ROM contents for saving later:
	unpatched := make([]byte, len(rom.Contents))
	copy(unpatched, rom.Contents)

	// attempt to patch the ROM file:
	patcher := factory.Patcher(rom)
	if err := patcher.Patch(); err != nil {
		log.Printf("root: romselected: patcher: %v\n", err)
		r.notifyError(fmt.Sprintf("could not patch ROM '%s': %v", rom.Name, err))
		return nil
	}

	r.romLock.Lock()
	r.unpatchedRomContents = unpatched
	r.rom, r.factory = rom, factory
	r.romLock.Unlock()

	// the games only read the patched ROM, so they share it:
	for _, s := range r.Sessions() {
		s.createGame(rom, factory, unpatched)
	}

	return nil
}

// patchedROM returns the ROM the sessions' games were created with.
func (r *Root) patchedROM() *snes.ROM {
	r.romLock.Lock()
	defer r.romLock.Unlock()
	return r.rom
}

// unpatchedROM returns a copy of the selected ROM's contents before o2 patched it, or nil.
func (r *Root) unpatchedROM() []byte {
	r.romLock.Lock()
	defer r.romLock.Unlock()
	if r.unpatchedRomContents == nil {
		return nil
	}
	return append([]byte(nil), r.unpatchedRomContents...)
}

// notifyError shows msg in the status and notification history of every session.
func (r *Root) notifyError(msg string) {
	for _, s := range r.Sessions() {
		s.notifyError(msg)
	}
}

// Debug mode:

// DebugMode is whether debug mode is on; it is on or off for every local player.
func (r *Root) DebugMode() bool {
	r.debugLock.Lock()
	defer r.debugLock.Unlock()
	return r.debugMode
}

// SetDebugMode switches debug mode on or off for every local player's game.
func (r *Root) SetDebugMode(on bool) {
	r.debugLock.Lock()
	r.debugMode = on
	r.debugLock.Unlock()
	r.debugViewModel.MarkDirty()

	for _, s := range r.Sessions() {
		if game := s.getGame(); game != nil {
			game.Notify("debugMode", on)
		}
	}
}

// Configuration:

func (r *Root) GetConfigName() string {
	return r.configName
}

func (r *Root) SetConfigName(configName string) {
	r.configName = configName
}

func (r *Root) getConfigFilePath(dir string) string {
	path := "config.json"
	configName := r.GetConfigName()

	if configName != "" {
		path = "config-" + configName + ".json"
	}

	return filepath.Join(dir, path)
}

// LoadConfiguration loads the configuration file: the shared settings, a session for each saved player (keeping
// those that already exist), and then the ROM, which creates the games.
func (r *Root) LoadConfiguration() bool {
	r.configLock.Lock()
	if r.isLoadingConfig {
		r.configLock.Unlock()
		return false
	}
	r.isLoadingConfig = true
	r.configLock.Unlock()

	defer func() {
		r.configLock.Lock()
		r.isLoadingConfig = false
		r.configLock.Unlock()
		log.Printf("root: loadConfiguration: loaded\n")
	}()
	log.Printf("root: loadConfiguration: loading...\n")

	// load saved config:
	dir, err := util.ConfigDir()
	if err != nil {
		log.Printf("root: loadConfiguration: could not find configuration directory: %v\n", err)
		return false
	}
	defaultPath := filepath.Join(dir, "config.json")
	path := r.getConfigFilePath(dir)

	b, err := os.ReadFile(path)
	if path != defaultPath && err != nil {
		// fall back to default config location:
		log.Printf("root: loadConfiguration: could not find read custom configuration file: %v\n", err)
		b, err = os.ReadFile(defaultPath)
	}

	if err != nil {
		log.Printf("root: loadConfiguration: could not find read configuration file: %v\n", err)
		return false
	}

	var config Config
	err = json.Unmarshal(b, &config)
	if err != nil {
		log.Printf("root: loadConfiguration: could not json unmarshal configuration file: %v\n", err)
		return false
	}
	config.upgrade()

	r.configLock.Lock()
	r.config = config
	r.configLock.Unlock()

	if d := config.Shared.DebugMode; d != nil {
		r.SetDebugMode(*d)
	}

	n := len(config.Sessions)
	if n == 0 {
		n = 1
	}
	r.ensureSessions(n)
	for i, s := range r.Sessions() {
		if i < len(config.Sessions) && config.Sessions[i] != nil {
			s.loadConfiguration(config.Sessions[i])
		}
	}

	// loading the ROM creates the games, which load their configuration:
	r.loadROMConfiguration(config.Shared.ROM)

	r.UpdateAndNotifyView()
	return true
}

func (r *Root) loadROMConfiguration(config *ROMConfiguration) {
	if config == nil {
		log.Printf("root: loadConfiguration: no rom config\n")
		return
	}

	r.romLock.Lock()
	r.romFolder = config.Folder
	r.romFilename = config.Filename
	r.romName = config.Name
	r.romLock.Unlock()
	if config.Name == "" {
		log.Printf("root: loadConfiguration: no rom name to load\n")
		return
	}

	dir, err := util.ConfigDir()
	if err != nil {
		log.Printf("root: loadConfiguration: could not find configuration directory: %v\n", err)
		return
	}

	path := filepath.Join(dir, "roms", config.Name)
	b, err := os.ReadFile(path)
	if err != nil {
		log.Printf("root: loadConfiguration: ReadFile('%s') failed: %v\n", path, err)
		r.notifyError(fmt.Sprintf("could not load the last ROM '%s': %v", config.Name, err))
		return
	}

	if err = r.romDataProvided(b); err != nil {
		log.Printf("root: loadConfiguration: ROM data failed: %v\n", err)
		return
	}
}

// romDataProvided selects the ROM with the given contents, named after the last name provided.
func (r *Root) romDataProvided(romImage []byte) error {
	r.romLock.Lock()
	name := r.romName
	r.romLock.Unlock()

	rom, err := snes.NewROM(name, romImage)
	if err != nil {
		r.notifyError(fmt.Sprintf("could not load ROM '%s': %v", name, err))
		return err
	}
	return r.ROMSelected(rom)
}

func (r *Root) SaveConfiguration() bool {
	r.configLock.Lock()
	defer r.configLock.Unlock()

	if r.isLoadingConfig {
		return false
	}

	log.Printf("root: saveConfiguration: saving configuration...\n")

	debugMode := r.DebugMode()
	config := Config{Version: configVersion, Shared: &SharedConfiguration{DebugMode: &debugMode}}

	romConfig, ok := r.saveROMConfiguration()
	if !ok {
		return false
	}
	config.Shared.ROM = romConfig

	for i, s := range r.Sessions() {
		sc := &SessionConfiguration{}
		// keep other games' configuration as-is:
		if i < len(r.config.Sessions) && r.config.Sessions[i] != nil {
			sc.Games = r.config.Sessions[i].Games
		}
		if !s.saveConfiguration(sc) {
			return false
		}
		config.Sessions = append(config.Sessions, sc)
	}
	config.fillVersion1()
	r.config = config

	b, err := json.MarshalIndent(&config, "", "  ")
	if err != nil {
		log.Printf("root: saveConfiguration: could not json marshal configuration file: %v\n", err)
		return false
	}

	dir, err := util.ConfigDir()
	if err != nil {
		log.Printf("root: saveConfiguration: could not find configuration directory: %v\n", err)
		return false
	}

	err = os.MkdirAll(dir, 0755)
	if err != nil {
		log.Printf("root: saveConfiguration: could not make directories along the path '%s': %v\n", dir, err)
	}

	path := r.getConfigFilePath(dir)

	err = os.WriteFile(path, b, 0644)
	if err != nil {
		log.Printf("root: saveConfiguration: could not write configuration file '%s': %v\n", path, err)
		return false
	}

	log.Printf("root: saveConfiguration: saved configuration to file '%s'\n", path)

	return true
}

// saveROMConfiguration saves the unpatched ROM to ~/.o2/roms and returns its configuration.
func (r *Root) saveROMConfiguration() (*ROMConfiguration, bool) {
	r.romLock.Lock()
	config := &ROMConfiguration{Folder: r.romFolder, Filename: r.romFilename}
	// the name of the ROM that was loaded, not of one that was named but then could not be loaded:
	var name string
	if r.rom != nil {
		name = r.rom.Name
	}
	contents := r.unpatchedRomContents
	r.romLock.Unlock()

	if name == "" || contents == nil {
		return config, true
	}

	dir, err := util.ConfigDir()
	if err != nil {
		log.Printf("root: saveConfiguration: could not find configuration directory: %v\n", err)
		return config, true
	}

	// save the unpatched rom:
	dir = filepath.Join(dir, "roms")
	err = os.MkdirAll(dir, 0755)
	if err != nil {
		log.Printf("root: saveConfiguration: could not make directories along the path '%s': %v\n", dir, err)
	}

	path := filepath.Join(dir, name)
	err = os.WriteFile(path, contents, 0644)
	if err != nil {
		log.Printf("root: saveConfiguration: could not write unpatched rom to '%s': %v\n", path, err)
		return config, true
	}

	config.Name = name
	return config, true
}
