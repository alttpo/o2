package engine

import "encoding/json"

// configVersion is the version of config.json that SaveConfiguration writes. Version 1 (no "version" field) holds one
// player: "snes", "rom", "server" and "games". Version 2 holds the settings shared by every local player in "shared"
// and each player's own in "sessions"; it also keeps the version 1 fields, filled from the first player, so that an
// older o2 still finds that player's settings.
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

// SharedConfiguration is what all local players share: the ROM, and the server and group they play in.
type SharedConfiguration struct {
	ROM    *ROMConfiguration          `json:"rom,omitempty"`
	Server *SharedServerConfiguration `json:"server,omitempty"`
}

type SharedServerConfiguration struct {
	HostName  string `json:"hostName"`
	GroupName string `json:"groupName"`
	Password  string `json:"password"`
}

// SessionConfiguration is one local player's own settings.
type SessionConfiguration struct {
	SNES   *SNESConfiguration         `json:"snes,omitempty"`
	Server *PlayerServerConfiguration `json:"server,omitempty"`
	// each game's configuration, by game name:
	Games map[string]json.RawMessage `json:"games,omitempty"`
}

type PlayerServerConfiguration struct {
	PlayerName string `json:"playerName"`
	Team       uint8  `json:"team"`
}

// upgrade turns a version 1 configuration into version 2 with one player; a version 2 one is left as it is.
func (c *Config) upgrade() {
	if c.Version >= 2 {
		if c.Shared == nil {
			c.Shared = &SharedConfiguration{}
		}
		return
	}

	c.Shared = &SharedConfiguration{ROM: c.ROM}
	session := &SessionConfiguration{SNES: c.SNES, Games: c.Games}
	if c.Server != nil {
		c.Shared.Server = &SharedServerConfiguration{
			HostName:  c.Server.HostName,
			GroupName: c.Server.GroupName,
			Password:  c.Server.Password,
		}
		session.Server = &PlayerServerConfiguration{
			PlayerName: c.Server.PlayerName,
			Team:       c.Server.Team,
		}
	}
	c.Sessions = []*SessionConfiguration{session}
	c.Version = configVersion
}

// fillVersion1 copies the shared settings and the first player's into the version 1 fields.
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
	c.Server = &ServerConfiguration{}
	if c.Shared != nil && c.Shared.Server != nil {
		c.Server.HostName = c.Shared.Server.HostName
		c.Server.GroupName = c.Shared.Server.GroupName
		c.Server.Password = c.Shared.Server.Password
	}
	if first.Server != nil {
		c.Server.PlayerName = first.Server.PlayerName
		c.Server.Team = first.Server.Team
	}
}
