package engine

import "encoding/json"

// configVersion is the version of config.json that SaveConfiguration writes. Version 1 (no "version" field) holds one
// player: "snes", "rom", "server" and "games". Version 2 holds the settings shared by every local player in "shared"
// and each player's own in "sessions"; it also keeps the version 1 fields, filled from the first player, so that an
// older o2 still finds that player's settings.
//
// Each player connects to a server of their own: a session's "server" holds its host, group and password as well as
// its name and team. "shared.server" is still written, from the first player, for an o2 that shared one server among
// its players, and a session saved by such an o2, without a host, takes it from there.
const configVersion = 2

type Config struct {
	Version int `json:"version,omitempty"`

	// version 2:
	Shared   *SharedConfiguration    `json:"shared,omitempty"`
	Sessions []*SessionConfiguration `json:"sessions,omitempty"`

	// version 1, and the first player's settings in version 2:
	SNES   *SNESConfiguration         `json:"snes,omitempty"`
	ROM    *ROMConfiguration          `json:"rom,omitempty"`
	Server *ServerConfiguration       `json:"server,omitempty"`
	Games  map[string]json.RawMessage `json:"games,omitempty"`
}

// SharedConfiguration is what all local players share: the ROM and debug mode.
type SharedConfiguration struct {
	ROM *ROMConfiguration `json:"rom,omitempty"`
	// the first player's server, for an o2 whose players shared one:
	Server *SharedServerConfiguration `json:"server,omitempty"`
	// DebugMode is switched on the /debug page for every player; nil in a configuration saved before it was shared,
	// where it was a setting of the first player's game:
	DebugMode *bool `json:"debugMode,omitempty"`
}

type SharedServerConfiguration struct {
	HostName  string `json:"hostName"`
	GroupName string `json:"groupName"`
	Password  string `json:"password"`
}

// SessionConfiguration is one local player's own settings.
type SessionConfiguration struct {
	SNES   *SNESConfiguration   `json:"snes,omitempty"`
	Server *ServerConfiguration `json:"server,omitempty"`
	// each game's configuration, by game name:
	Games map[string]json.RawMessage `json:"games,omitempty"`
}

// upgrade turns a version 1 configuration into version 2 with one player, and gives each player of a version 2 one
// without a server of their own the one that was shared.
func (c *Config) upgrade() {
	if c.Version < 2 {
		c.Shared = &SharedConfiguration{ROM: c.ROM}
		session := &SessionConfiguration{SNES: c.SNES, Games: c.Games}
		if c.Server != nil {
			server := *c.Server
			session.Server = &server
		}
		c.Sessions = []*SessionConfiguration{session}
		c.Version = configVersion
	}
	if c.Shared == nil {
		c.Shared = &SharedConfiguration{}
	}

	if shared := c.Shared.Server; shared != nil {
		for _, s := range c.Sessions {
			if s == nil {
				continue
			}
			if s.Server == nil {
				s.Server = &ServerConfiguration{}
			}
			if s.Server.HostName == "" {
				s.Server.HostName = shared.HostName
				s.Server.GroupName = shared.GroupName
				s.Server.Password = shared.Password
			}
		}
	}

	if c.Shared.DebugMode == nil {
		c.Shared.DebugMode = c.firstPlayerDebugMode()
	}
}

// firstPlayerDebugMode finds debug mode in the first player's game settings, where it was before it was shared.
func (c *Config) firstPlayerDebugMode() *bool {
	if len(c.Sessions) == 0 || c.Sessions[0] == nil {
		return nil
	}
	for _, raw := range c.Sessions[0].Games {
		var g struct {
			DebugMode *bool `json:"debugMode"`
		}
		if json.Unmarshal(raw, &g) == nil && g.DebugMode != nil {
			return g.DebugMode
		}
	}
	return nil
}

// fillVersion1 copies the shared settings and the first player's into the version 1 fields, and the first player's
// server into shared.server.
func (c *Config) fillVersion1() {
	c.SNES, c.ROM, c.Server, c.Games = nil, nil, nil, nil
	if c.Shared != nil {
		c.ROM = c.Shared.ROM
	}
	if len(c.Sessions) == 0 {
		return
	}
	first := c.Sessions[0]
	c.SNES = first.SNES
	c.Games = first.Games
	if first.Server != nil {
		server := *first.Server
		c.Server = &server
		if c.Shared != nil {
			c.Shared.Server = &SharedServerConfiguration{
				HostName:  server.HostName,
				GroupName: server.GroupName,
				Password:  server.Password,
			}
		}
	}
}
