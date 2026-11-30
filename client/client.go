package client

import (
	"log"
	"o2/client/protocol05"
	"o2/udpclient"
	"strings"
	"sync/atomic"
	"time"
)

type Client struct {
	udpclient.UDPClient

	// model state:
	group    string
	password string
	hostName string
	// spectator is read by the game loop and set by the web UI:
	spectator atomic.Bool
}

func NewClient() *Client {
	return NewNamedClient("client")
}

// NewNamedClient creates a client whose log lines are tagged with name, to tell apart the clients of local players.
func NewNamedClient(name string) *Client {
	c := &Client{}
	udpclient.MakeUDPClient(name, &c.UDPClient)
	return c
}

func (c *Client) Group() []byte { return []byte(c.group) }

// SetGroup sets the group to join; the server ignores surrounding whitespace and case.
func (c *Client) SetGroup(group string) {
	c.group = strings.TrimSpace(group)
	log.Printf("client: actual group name '%s'\n", c.group)
}

// Password is the group's password, empty for a group without one. It never leaves the client; see protocol05's auth.go.
func (c *Client) Password() string { return c.password }

// SetPassword sets the password of the group to join: it's set on the group if this player is the first to join it,
// and proven otherwise.
func (c *Client) SetPassword(password string) { c.password = password }

// Spectator reports whether to join the group as a spectator; see games.Client.
func (c *Client) Spectator() bool { return c.spectator.Load() }

// SetSpectator sets whether to join as a spectator. The game rejoins when it changes.
func (c *Client) SetSpectator(spectator bool) { c.spectator.Store(spectator) }

func (c *Client) SetHostName(hostName string) { c.hostName = hostName }
func (c *Client) HostName() string            { return c.hostName }

// Disconnect tells the server we left the group (best effort, so twice) and disconnects.
func (c *Client) Disconnect() {
	if c.IsConnected() {
		for i := 0; i < 2; i++ {
			if err := c.WriteTimeout(protocol05.MakeLeave(), 50*time.Millisecond); err != nil {
				break
			}
		}
		// let the write loop send them before the connection closes:
		time.Sleep(20 * time.Millisecond)
	}
	c.UDPClient.Disconnect()
}
