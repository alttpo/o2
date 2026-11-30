package games

type Client interface {
	Group() []byte
	Password() string
	// Spectator reports whether to join as a spectator: hidden from the others, sending nothing they'd see:
	Spectator() bool
	IsConnected() bool
	Write() chan<- []byte
	Read() <-chan []byte
}
