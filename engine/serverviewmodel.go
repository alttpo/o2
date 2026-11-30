package engine

import (
	"fmt"
	"o2/interfaces"
	"o2/util/env"
	"sync"
	"sync/atomic"
)

// ServerViewModel is a session's connection to a server: the server, group and password, and the player's name and
// team. Each local player connects on their own.
type ServerViewModel struct {
	commands map[string]interfaces.Command

	s *Session

	// the client's disconnect callback marks the view model dirty while a command may update it:
	isDirty atomic.Bool

	// guards IsConnected, and HostName, GroupName and Password, which the session reads to connect:
	lock sync.Mutex

	IsConnected bool   `json:"isConnected"`
	HostName    string `json:"hostName"`
	GroupName   string `json:"groupName"`
	Password    string `json:"password"`
	Team        uint8  `json:"team"`
	PlayerName  string `json:"playerName"`
	// Spectator joins the group hidden and receive-only, to watch the players (see games/alttp/spectate.go):
	Spectator bool `json:"spectator"`
}

// ServerConfiguration is a session's server settings; in version 1, the one player's.
type ServerConfiguration struct {
	HostName   string `json:"hostName"`
	GroupName  string `json:"groupName"`
	Password   string `json:"password"`
	Team       uint8  `json:"team"`
	PlayerName string `json:"playerName"`
	Spectator  bool   `json:"spectator"`
}

func (v *ServerViewModel) LoadConfiguration(config *ServerConfiguration) {
	if config == nil {
		v.s.logf("serverviewmodel: loadConfiguration: no config\n")
		return
	}

	args := &setFieldArgs{
		Team:       &config.Team,
		PlayerName: &config.PlayerName,
		Spectator:  &config.Spectator,
	}
	if config.HostName != "" {
		args.HostName = &config.HostName
		args.GroupName = &config.GroupName
		args.Password = &config.Password
	}

	cmd := setFieldCmd{v}
	err := cmd.Execute(args)
	if err != nil {
		v.s.logf("serverviewmodel: loadConfiguration: setField command failed: %v\n", err)
		return
	}
}

func (v *ServerViewModel) SaveConfiguration(config *ServerConfiguration) {
	if config == nil {
		v.s.logf("serverviewmodel: saveConfiguration: no config\n")
		return
	}

	config.HostName, config.GroupName, config.Password = v.settings()
	config.PlayerName = v.PlayerName
	config.Team = v.Team
	config.Spectator = v.Spectator
}

// settings returns the server, group and password the session connects with.
func (v *ServerViewModel) settings() (hostName, groupName, password string) {
	v.lock.Lock()
	defer v.lock.Unlock()
	return v.HostName, v.GroupName, v.Password
}

func (v *ServerViewModel) Update() {
	v.lock.Lock()
	v.IsConnected = v.s.client.IsConnected()
	v.lock.Unlock()

	if game := v.s.getGame(); game != nil {
		game.Notify("team", v.Team)
		game.Notify("playerName", v.PlayerName)
	}
}

func NewServerViewModel(s *Session) *ServerViewModel {
	v := &ServerViewModel{
		s:           s,
		IsConnected: false,
		HostName:    "alttp.online",
		GroupName:   "group",
	}
	// a session added while the page is open sends its view model on the next update:
	v.isDirty.Store(true)
	v.commands = map[string]interfaces.Command{
		"connect":    &ServerConnectCommand{v},
		"disconnect": &ServerDisconnectCommand{v},
		"setField":   &setFieldCmd{v},
	}

	return v
}

func (v *ServerViewModel) IsDirty() bool {
	return v.isDirty.Load()
}

func (v *ServerViewModel) ClearDirty() {
	v.isDirty.Store(false)
}

func (v *ServerViewModel) MarkDirty() {
	v.isDirty.Store(true)
}

func (v *ServerViewModel) CommandFor(command string) (ce interfaces.Command, err error) {
	var ok bool
	ce, ok = v.commands[command]
	if !ok {
		err = fmt.Errorf("serverviewmodel: no command '%s' found", command)
	}
	return
}

// Commands

// ServerConnectCommand connects the session to its server.
type ServerConnectCommand struct{ v *ServerViewModel }

func (ce *ServerConnectCommand) CreateArgs() interfaces.CommandArgs { return nil }
func (ce *ServerConnectCommand) Execute(_ interfaces.CommandArgs) error {
	s := ce.v.s

	s.logf("serverviewmodel: connect()\n")

	defer func() {
		s.UpdateAndNotifyView()
		s.SaveConfiguration()
	}()

	return s.connectServer()
}

// Disconnected updates the view once the connection to the server closed, which happens on network errors too.
func (v *ServerViewModel) Disconnected() {
	v.lock.Lock()
	unchanged := v.IsConnected == v.s.client.IsConnected()
	v.lock.Unlock()
	if unchanged {
		return
	}
	v.s.logf("serverviewmodel: disconnected\n")
	v.MarkDirty()
	v.s.UpdateAndNotifyView()
}

// ServerDisconnectCommand disconnects the session from its server.
type ServerDisconnectCommand struct{ v *ServerViewModel }

func (ce *ServerDisconnectCommand) CreateArgs() interfaces.CommandArgs { return nil }
func (ce *ServerDisconnectCommand) Execute(_ interfaces.CommandArgs) error {
	s := ce.v.s

	s.logf("serverviewmodel: disconnect()\n")

	s.disconnectServer()

	s.UpdateAndNotifyView()
	s.SaveConfiguration()

	return nil
}

type setFieldCmd struct{ v *ServerViewModel }
type setFieldArgs struct {
	HostName   *string `json:"hostName"`
	GroupName  *string `json:"groupName"`
	Password   *string `json:"password"`
	Team       *uint8  `json:"team"`
	PlayerName *string `json:"playerName"`
	Spectator  *bool   `json:"spectator"`
}

func (c *setFieldCmd) CreateArgs() interfaces.CommandArgs { return &setFieldArgs{} }

func (c *setFieldCmd) Execute(args interfaces.CommandArgs) error {
	f, ok := args.(*setFieldArgs)
	if !ok {
		return fmt.Errorf("invalid args type for command")
	}

	s := c.v.s
	game := s.getGame()

	if f.HostName != nil || f.GroupName != nil || f.Password != nil {
		c.v.lock.Lock()
		if f.HostName != nil {
			c.v.HostName = *f.HostName
		}
		if f.GroupName != nil {
			c.v.GroupName = *f.GroupName
		}
		if f.Password != nil {
			c.v.Password = *f.Password
		}
		c.v.lock.Unlock()
		s.serverSettingsChanged(f.GroupName, f.Password)
	}
	if f.Team != nil {
		c.v.Team = *f.Team
		if game != nil {
			game.Notify("team", c.v.Team)
		}
		c.v.MarkDirty()
	}
	if f.Spectator != nil {
		c.v.Spectator = *f.Spectator
		// the game rejoins as a spectator or a player:
		s.client.SetSpectator(c.v.Spectator)
		if game != nil {
			game.Notify("spectator", c.v.Spectator)
		}
		c.v.MarkDirty()
	}
	if f.PlayerName != nil {
		c.v.PlayerName = *f.PlayerName
		if game != nil {
			game.Notify("playerName", c.v.PlayerName)
		}
		c.v.MarkDirty()
	}

	s.UpdateAndNotifyView()
	s.SaveConfiguration()

	return nil
}

var defaultServerPort string

func init() {
	defaultServerPort = env.GetOrDefault("O2_DEFAULT_SERVER_PORT", "4590")
}
