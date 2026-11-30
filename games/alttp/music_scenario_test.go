package alttp

import (
	"testing"

	"github.com/alttpo/snes/mapping/lorom"
	"o2/snes"
)

// TestMusicScenario_DisableAndRestart runs g1's game with NMI simulated: each frame the game requests the track in req
// (if not 0), the hook at the start of NMI runs, then the rest of the game's NMI sends what is left in $012C unless it
// is the last track sent ($0133), and records it in sent.
func TestMusicScenario_DisableAndRestart(t *testing.T) {
	h := newSfxScenario(t)
	e := h.gs[0].e
	const musicCmd, musicTune, musicLast = 0x012C, 0x0130, 0x0133

	var req uint8
	var sent []uint8
	h.gs[0].beforeEmulate = func() {
		e.WRAM[musicCmd] = req
		req = 0
		runTestNMI(t, e)
		if c := e.WRAM[musicCmd]; c != 0 && c != e.WRAM[musicLast] {
			sent = append(sent, c)
			e.WRAM[musicLast] = c
			if c < 0xF2 {
				e.WRAM[musicTune] = c
			}
		}
		e.WRAM[musicCmd] = 0
	}
	run := func(n int) { sent = nil; h.frames(n) }

	// enabled: a request goes through
	req = 0x0D
	run(3)
	if len(sent) != 1 || sent[0] != 0x0D {
		t.Fatalf("enabled: sent % x; expected 0d", sent)
	}

	// disabled: the track playing is faded out once
	e.SRAM[musicOffAddr&0x7FFF] = 1
	run(3)
	if len(sent) != 1 || sent[0] != 0xF1 {
		t.Fatalf("disabled: sent % x; expected a fade out (f1)", sent)
	}

	// the game's overworld transition: fade, then the area's track; nothing is sent and the game believes the track plays
	req = 0xF1
	run(2)
	req = 0x07
	run(3)
	if len(sent) != 0 {
		t.Fatalf("disabled: sent % x; expected nothing", sent)
	}
	if got := e.WRAM[musicTune]; got != 0x07 {
		t.Fatalf("disabled: the game's current track is $%02x; expected $07", got)
	}
	if got := e.SRAM[musicWantedAddr&0x7FFF]; got != 0x07 {
		t.Fatalf("remembered track $%02x; expected $07", got)
	}

	// the randomizer's Skull Woods track repeats and is swallowed:
	req = 0x0F
	run(3)
	if len(sent) != 0 {
		t.Fatalf("disabled: sent % x for skull woods; expected nothing", sent)
	}
	req = 0x07
	run(3)

	// a jingle that plays once is sent, which the game can wait for, and is not remembered:
	req = 0x13
	run(3)
	if len(sent) != 1 || sent[0] != 0x13 {
		t.Fatalf("disabled: sent % x for a jingle; expected 13", sent)
	}
	if got := e.SRAM[musicWantedAddr&0x7FFF]; got != 0x07 {
		t.Fatalf("remembered track $%02x after a jingle; expected $07", got)
	}

	// enabled again: the last track that repeats restarts once, even though $0133 held the jingle's number
	e.SRAM[musicOffAddr&0x7FFF] = 0
	run(4)
	if len(sent) != 1 || sent[0] != 0x07 {
		t.Fatalf("restart: sent % x; expected 07 once", sent)
	}

	// toggled again with no request from the game in between: the track playing fades out, then restarts each time
	for i := 0; i < 3; i++ {
		e.SRAM[musicOffAddr&0x7FFF] = 1
		run(3)
		if len(sent) != 1 || sent[0] != 0xF1 {
			t.Fatalf("toggle %d: disabled: sent % x; expected a fade out (f1)", i, sent)
		}
		e.SRAM[musicOffAddr&0x7FFF] = 0
		run(4)
		if len(sent) != 1 || sent[0] != 0x07 {
			t.Fatalf("toggle %d: restart: sent % x; expected 07 once", i, sent)
		}
	}
}

func TestMusicRequestAddr(t *testing.T) {
	_, rom, err := createTestEmulator("ZELDANODENSETSU", testWriter{t})
	if err != nil {
		t.Fatal(err)
	}
	pak, _ := lorom.BusAddressToPak(musicRequestOperandAddr)
	for _, c := range []struct {
		operand byte
		want    uint32
	}{{0x2C, 0x7E012C}, {0x2B, 0x7E012B}, {0x2D, 0}} {
		rom.Contents[pak] = c.operand
		if got := musicRequestAddr(rom); got != c.want {
			t.Errorf("operand $%02x: request at $%06x; expected $%06x", c.operand, got, c.want)
		}
	}
}

func TestMusicFallbacksFor(t *testing.T) {
	_, rom, err := createTestEmulator("ZELDANODENSETSU", testWriter{t})
	if err != nil {
		t.Fatal(err)
	}
	if fbs := musicFallbacksFor(rom); fbs != nil {
		t.Fatalf("vanilla ROM: fallbacks %v; expected none", fbs)
	}
	// the randomizer's MSUExtendedFallbackList (tables.asm):
	list := []byte{
		0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0A, 0x0B, 0x0C, 0x0D, 0x0E, 0x0D, 0x10,
		0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18, 0x19, 0x1A, 0x1B, 0x1C, 0x1D, 0x1E, 0x1F, 0x20,
		0x21, 0x22, 0x11, 0x11, 0x10, 0x16, 0x16, 0x16, 0x16, 0x16, 0x11, 0x16, 0x16, 0x16, 0x15, 0x15,
		0x15, 0x15, 0x15, 0x15, 0x15, 0x15, 0x15, 0x15, 0x15, 0x15, 0x16, 0x02, 0x09, 0x00, 0x00, 0x00,
	}
	copy(rom.Contents[0x40000:], list)
	want := []musicFallback{
		{0x0F, 0x0F, 0x0D}, {35, 36, 0x11}, {37, 37, 0x10}, {38, 42, 0x16}, {43, 43, 0x11}, {44, 46, 0x16},
		{47, 58, 0x15}, {59, 59, 0x16}, {60, 60, 0x02}, {61, 61, 0x09},
	}
	fbs := musicFallbacksFor(rom)
	if len(fbs) != len(want) {
		t.Fatalf("fallbacks %v; expected %v", fbs, want)
	}
	for i := range want {
		if fbs[i] != want[i] {
			t.Fatalf("fallbacks %v; expected %v", fbs, want)
		}
	}
}

// TestMusic_RandomizerExtendedTracks runs the hook at the start of NMI of a randomizer whose NMI reads the request from
// $012B: its extended tracks (Skull Woods' $0F, a dungeon's 35+) are swallowed while the music is disabled, and the game
// believes the SPC track they fall back to plays, as it would.
func TestMusic_RandomizerExtendedTracks(t *testing.T) {
	e, _, err := createTestEmulatorPrepTest("ZELDANODENSETSU", testWriter{t}, nil, func(rom *snes.ROM) {
		pak, _ := lorom.BusAddressToPak(musicRequestOperandAddr)
		rom.Contents[pak] = 0x2B
		copy(rom.Contents[0x40000:], []byte{
			0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0A, 0x0B, 0x0C, 0x0D, 0x0E, 0x0D, 0x10,
			0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18, 0x19, 0x1A, 0x1B, 0x1C, 0x1D, 0x1E, 0x1F, 0x20,
			0x21, 0x22, 0x11, 0x11, 0x10, 0x16, 0x16, 0x16, 0x16, 0x16, 0x11, 0x16, 0x16, 0x16, 0x15, 0x15,
			0x15, 0x15, 0x15, 0x15, 0x15, 0x15, 0x15, 0x15, 0x15, 0x15, 0x16, 0x02, 0x09, 0x00, 0x00, 0x00,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	const musicReq, musicTune, musicLast = 0x012B, 0x0130, 0x0133
	e.WRAM[0x10] = 0x09
	e.SRAM[musicOffAddr&0x7FFF] = 1
	e.SRAM[musicWasOffAddr&0x7FFF] = 1
	for _, c := range []struct{ req, spc uint8 }{
		{0x0F, 0x0D}, {0x0D, 0x0D}, {35, 0x11}, {37, 0x10}, {40, 0x16}, {50, 0x15}, {60, 0x02}, {61, 0x09}, {0x16, 0x16},
	} {
		e.WRAM[musicReq] = c.req
		runTestNMI(t, e)
		if got := e.WRAM[musicReq]; got != 0 {
			t.Errorf("track $%02x: request $%02x left; expected it swallowed", c.req, got)
		}
		if tune, last := e.WRAM[musicTune], e.WRAM[musicLast]; tune != c.spc || last != c.spc {
			t.Errorf("track $%02x: $0130 $%02x, $0133 $%02x; expected $%02x", c.req, tune, last, c.spc)
		}
		if got := e.SRAM[musicWantedAddr&0x7FFF]; got != c.req {
			t.Errorf("track $%02x: remembered $%02x; expected the track requested", c.req, got)
		}
	}
}
