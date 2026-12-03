package underworldmap

import (
	"bytes"
	"os"
	"testing"
)

// A randomizer's own text (AltText): its DialogOverride reads the message from its buffer while its flag is set. A
// session given a message's bytes as that text, in message 0, draws what the game draws for the message. Skipped
// unless ALTTP_RANDO_ROM names a z3randomizer-based ROM (VT, door or overworld randomizer).
func TestMenusAltText(t *testing.T) {
	path := os.Getenv("ALTTP_RANDO_ROM")
	if path == "" {
		t.Skip("ALTTP_RANDO_ROM not set")
	}
	rom, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewMenus(rom)
	if err != nil {
		t.Fatal(err)
	}
	if !m.altOK {
		t.Fatal("no DialogOverride found")
	}
	if m.alt.Flag != 0x15035 || m.alt.Buffer != 0x15700 {
		t.Logf("AltTextFlag at $%05x, DialogBuffer at $%05x", m.alt.Flag, m.alt.Buffer)
	}
	sram := make([]byte, saveDataSize)
	draw := func(st TextState) (*TextScreen, []byte) {
		s := m.NewTextSession()
		defer s.Close()
		m.mu.Lock()
		defer m.mu.Unlock()
		m.owner = s
		if err := s.start(&st, false); err != nil {
			t.Fatal(err)
		}
		w := m.e.sys.WRAM[:]
		// the message the game decompressed:
		msg := w[0x11200 : 0x11200+AltTextSize]
		if n := bytes.IndexByte(msg, 0x7F); n >= 0 {
			msg = msg[:n+1]
		}
		msg = bytes.Clone(msg)
		// the first page, A held through the waits:
		for i := 0; i < 200 && w[wramTextRender] < 4; i++ {
			w[wramJoyHeldL], w[wramJoyNewH], w[wramJoyNewL] = 0x80, 0, 0
			if err := s.frame(); err != nil {
				t.Fatal(err)
			}
		}
		return s.screen(), msg
	}
	checked := 0
	for id := uint16(1); id < 0x180 && checked < 8; id += 7 {
		want, msg := draw(TextState{SRAM: sram, Module: 0x0E, Message: id, MessagingModule: 1})
		if len(msg) < 24 || msg[len(msg)-1] != 0x7F {
			// little to draw (a randomizer empties many messages), or longer than the randomizer's buffer:
			continue
		}
		checked++
		got, _ := draw(TextState{SRAM: sram, Module: 0x0E, Message: 0, MessagingModule: 1, Alt: msg})
		plain, _ := draw(TextState{SRAM: sram, Module: 0x0E, Message: 0, MessagingModule: 1})
		if got.Chr == plain.Chr {
			t.Errorf("message $%03x: the randomizer's text drew message 0", id)
		}
		if got.Chr != want.Chr {
			t.Errorf("message $%03x: the randomizer's text drew other characters than the message", id)
		}
		if got.Tilemap != want.Tilemap {
			t.Errorf("message $%03x: the randomizer's text drew another tilemap than the message", id)
		}
	}
	if checked < 4 {
		t.Errorf("only %d messages checked", checked)
	}
}
