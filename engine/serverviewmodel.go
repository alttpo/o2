package engine

import (
	"fmt"
	"o2/interfaces"
	"o2/util/env"
)

// ServerViewModel shows a session the server and group that all sessions share, and its own player name and team.
type ServerViewModel struct {
	commands map[string]interfaces.Command

	s *Session

	isDirty bool

	IsConnected bool   `json:"isConnected"`
	HostName    string `json:"hostName"`
	GroupName   string `json:"groupName"`
	Password    string `json:"password"`
	Team        uint8  `json:"team"`
	PlayerName  string `json:"playerName"`
}

// ServerConfiguration is the version 1 configuration of the server, which a single player had to themselves.
type ServerConfiguration struct {
	HostName   string `json:"hostName"`
	GroupName  string `json:"groupName"`
	Password   string `json:"password"`
	Team       uint8  `json:"team"`
	PlayerName string `json:"playerName"`
}

func (v *ServerViewModel) LoadConfiguration(config *PlayerServerConfiguration) {
	if config == nil {
		v.s.logf("serverviewmodel: loadConfiguration: no config\n")
		return
	}

	args := &setFieldArgs{
		Team:       new(uint8),
		PlayerName: new(string),
	}
	*args.Team = config.Team
	*args.PlayerName = config.PlayerName

	cmd := setFieldCmd{v}
	err := cmd.Execute(args)
	if err != nil {
		v.s.logf("serverviewmodel: loadConfiguration: setField command failed: %v\n", err)
		return
	}
}

func (v *ServerViewModel) SaveConfiguration(config *PlayerServerConfiguration) {
	if config == nil {
		v.s.logf("serverviewmodel: saveConfiguration: no config\n")
		return
	}

	config.PlayerName = v.PlayerName
	config.Team = v.Team
}

func (v *ServerViewModel) Update() {
	v.HostName, v.GroupName, v.Password = v.s.root.serverSettings()
	v.IsConnected = v.s.client.IsConnected()

	if game := v.s.getGame(); game != nil {
		game.Notify("team", v.Team)
		game.Notify("playerName", v.PlayerName)
	}
}

func NewServerViewModel(s *Session) *ServerViewModel {
	v := &ServerViewModel{
		s:           s,
		IsConnected: false,
		// a session added while the page is open sends its view model on the next update:
		isDirty: true,
	}
	v.HostName, v.GroupName, v.Password = s.root.serverSettings()

	v.commands = map[string]interfaces.Command{
		"connect":    &ServerConnectCommand{v},
		"disconnect": &ServerDisconnectCommand{v},
		"setField":   &setFieldCmd{v},
	}

	return v
}

func (v *ServerViewModel) IsDirty() bool {
	return v.isDirty
}

func (v *ServerViewModel) ClearDirty() {
	v.isDirty = false
}

func (v *ServerViewModel) MarkDirty() {
	v.isDirty = true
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

// ServerConnectCommand connects every local player to the server.
type ServerConnectCommand struct{ v *ServerViewModel }

func (ce *ServerConnectCommand) CreateArgs() interfaces.CommandArgs { return nil }
func (ce *ServerConnectCommand) Execute(_ interfaces.CommandArgs) error {
	root := ce.v.s.root

	ce.v.s.logf("serverviewmodel: connect()\n")

	defer func() {
		root.UpdateAndNotifyView()
		root.SaveConfiguration()
	}()

	return root.ConnectServer()
}

// Disconnected updates the view once the connection to the server closed, which happens on network errors too.
func (v *ServerViewModel) Disconnected() {
	if v.IsConnected == v.s.client.IsConnected() {
		return
	}
	v.s.logf("serverviewmodel: disconnected\n")
	v.MarkDirty()
	v.s.UpdateAndNotifyView()
}

// ServerDisconnectCommand disconnects every local player from the server.
type ServerDisconnectCommand struct{ v *ServerViewModel }

func (ce *ServerDisconnectCommand) CreateArgs() interfaces.CommandArgs { return nil }
func (ce *ServerDisconnectCommand) Execute(_ interfaces.CommandArgs) error {
	root := ce.v.s.root

	ce.v.s.logf("serverviewmodel: disconnect()\n")

	root.DisconnectServer()

	root.UpdateAndNotifyView()
	root.SaveConfiguration()

	return nil
}

type setFieldCmd struct{ v *ServerViewModel }
type setFieldArgs struct {
	// shared by all local players:
	HostName  *string `json:"hostName"`
	GroupName *string `json:"groupName"`
	Password  *string `json:"password"`
	// the session's own:
	Team       *uint8  `json:"team"`
	PlayerName *string `json:"playerName"`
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
		s.root.setServerSettings(f.HostName, f.GroupName, f.Password)
	}
	if f.Team != nil {
		c.v.Team = *f.Team
		if game != nil {
			game.Notify("team", c.v.Team)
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
