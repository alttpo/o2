package games

import (
	"encoding/json"
	"log"
	"o2/interfaces"
	"o2/snes"
)

type Game interface {
	SyncableGame
	interfaces.KeyValueNotifier

	// Name returns the factory name that instantiated this Game instance
	Name() string

	ProvideConfigurationSystem(configurationSystem interfaces.ConfigurationSystem)
	LoadConfiguration(config json.RawMessage)
	ConfigurationModel() interface{}

	ProvideQueue(queue snes.Queue)
	ProvideClient(client Client)
	ProvideViewModelContainer(container interfaces.ViewModelContainer)

	Notify(key string, value interface{})

	Title() string
	Description() string

	IsRunning() bool
	Stopped() <-chan struct{}

	Reset()
	Start()
	Stop()
}

// LoggerUser is a Game that logs to a logger the engine provides right after creating the game, which tags the lines
// with the local player the game is for.
type LoggerUser interface {
	ProvideLogger(logger *log.Logger)
}

// UnpatchedROMUser is a Game that wants the contents of the ROM it was created with as they were before it was
// patched; the engine provides them right after creating the game.
type UnpatchedROMUser interface {
	ProvideUnpatchedROM(rom []byte)
}

// LocalPeersUser is a Game that wants the games of the other local players of this o2 (one per SNES device); the
// engine provides a function returning the games of all its local players, this one included, right after creating
// the game. The function is safe to call from any goroutine.
type LocalPeersUser interface {
	ProvideLocalPeers(games func() []Game)
}
