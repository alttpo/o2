package alttp

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"o2/client/protocol05"
	"o2/games/alttp/underworldmap"
	"o2/snes"
	"os"
	"testing"
	"time"
)

// The sprite sheets o2 decompresses for the views' OBJ name table 1 (spriteSheetChrs) are the ones the game's own
// InitializeTilesets loads, in the views' loader's emulator, for the sheets a sprite set can name ($0C and up; those
// below are the uncompressed common sheets, which LoadCommonSprites loads).
func TestSpriteSheetChrs_MatchGame(t *testing.T) {
	for _, tc := range []struct{ name, env, path string }{
		{"US", "O2_TEST_ROM_US", "../../../alttp-us.sfc"},
		{"JP", "O2_TEST_ROM_JP", "../../../alttp-jp.sfc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := os.Getenv(tc.env)
			if path == "" {
				path = tc.path
			}
			contents, err := os.ReadFile(path)
			if err != nil {
				t.Skipf("no %s ROM available (set %s): %v", tc.name, tc.env, err)
			}
			rom, err := snes.NewROM(path, contents)
			if err != nil {
				t.Fatal(err)
			}
			g := NewGame(rom)
			l := underworldmap.NewLoader(contents)
			for n := 0x0C; n < 0x60; n += 4 {
				sheets := [4]uint8{uint8(n), uint8(n + 1), uint8(n + 2), uint8(n + 3)}
				want, err := l.ObjChrOf(sheets)
				if err != nil {
					t.Fatal(err)
				}
				for k, s := range sheets {
					got, err := g.spriteSheetChrs(s)
					if err != nil {
						t.Fatalf("sheet $%02x: %v", s, err)
					}
					o := (0x100 + k*0x40) * 32
					if !bytes.Equal(got, want[o:o+0x40*32]) {
						t.Errorf("sheet $%02x differs from the game's", s)
					}
				}
			}
		})
	}
}

// MsgOAM goes through serialization unchanged, and only the entries on screen are sent.
func TestFullOAM_Message(t *testing.T) {
	var buf [fullOAMSize]byte
	for i := 0; i < 0x80; i++ {
		buf[fullOAMEntries+i*4+1] = 0xF0
	}
	copy(buf[fullOAMEntries+5*4:], []byte{0x10, 0x20, 0x30, 0x2F})
	buf[fullOAMExt+5] = 0x03
	copy(buf[fullOAMEntries+9*4:], []byte{0x40, 0x50, 0x60, 0x0B})
	entries := fullOAMEntriesOf(buf[:])
	if len(entries) != 2 || entries[0] != (fullOAMEntry{0x10, 0x20, 0x30, 0x2F, 0x03}) ||
		entries[1] != (fullOAMEntry{0x40, 0x50, 0x60, 0x0B, 0x00}) {
		t.Fatalf("entries %v", entries)
	}
	var b bytes.Buffer
	if err := SerializeOAM(&b, -3, 0x1234, [4]uint8{1, 2, 3, 4}, entries); err != nil {
		t.Fatal(err)
	}
	g := &Game{}
	var p Player
	r := bytes.NewReader(b.Bytes()[1:])
	if err := g.DeserializeOAM(&p, r); err != nil {
		t.Fatal(err)
	}
	if r.Len() != 0 {
		t.Fatalf("%d bytes left", r.Len())
	}
	if p.OAM.xoffs != -3 || p.OAM.yoffs != 0x1234 || p.OAM.sheets != [4]uint8{1, 2, 3, 4} || len(p.OAM.entries) != 2 ||
		p.OAM.entries[1] != entries[1] || time.Since(p.OAM.received) > time.Minute {
		t.Fatalf("deserialized %+v", p.OAM)
	}
	_ = io.EOF
}

// The whole OAM table costs nothing until someone watches: no copy, no reads and no packets while nobody does or
// while a player watches only itself (its own view gets the table from its SNES), and broadcast-watchers to the
// watcher alone while another player watches; it stops when they stop.
func TestFullOAM_OnlyWhileWatched(t *testing.T) {
	h := newSpectatorScenario(t, false)
	h.inRoom(0, rmRoom)
	h.inRoom(1, rmOtherRoom)
	h.inArea(2, 0x1E)
	for i := range h.gs {
		h.gs[i].g.SetTTL(h.gs[i].g.local, 255)
	}
	g1 := h.gs[0]
	g1item := uint8(3)
	// a randomizer's standing item in its graphics slot 5 (the test ROM isn't one; see underworldmap/dropgfx.go):
	g1drop := uint8(0x09)
	g1.g.dropSlotsOK = true
	// g1's screen shows Link and an enemy of name table 1, and its sprite sheets:
	g1.beforeEmulate = func() {
		e := g1.e
		for i := 0; i < 0x80; i++ {
			e.WRAM[0x0800+i*4+1] = 0xF0
		}
		copy(e.WRAM[0x0800+0x10*4:], []byte{0x30, 0x38, 0x00, 0x2E})
		copy(e.WRAM[0x0800+0x40*4:], []byte{0x60, 0x70, 0x80, 0x2B})
		e.WRAM[0x0A20+0x10], e.WRAM[0x0A20+0x40] = 0x02, 0x02
		copy(e.WRAM[0xC2FC:], []byte{0x46, 0x47, 0x48, 0x49})
		// the hookshot selected, for the views' HUD:
		e.WRAM[0x0202] = g1item
		e.WRAM[underworldmap.DropSlotsWRAM+5] = g1drop
	}
	// what g1 sends and its bytes, and the relays of g1 each client gets:
	var watchers, watch, bytesSent int
	got := map[int]int{}
	h.s.onRequest = func(from int, pkt []byte) {
		if from != 0 {
			return
		}
		bytesSent += len(pkt)
		switch k, _, _ := protocol05.Header(pkt); k {
		case protocol05.BroadcastWatchers:
			watchers++
		case protocol05.SetWatching:
			watch++
		}
	}
	h.s.onDeliver = func(from, to int, pkt []byte) {
		if m, err := protocol05.Decode(pkt); err == nil && from == 0 && m.Kind == protocol05.RelayAll {
			if hasMessage(m.Data, MsgOAM) {
				got[to]++
			}
		}
	}
	gate := func() bool { return g1.e.SRAM[gatesAddr&0x7FFF]&gateFullOAM != 0 }
	// past the join's catch-ups, and lined up with the refreshes, so that the windows compared send the same:
	h.frames(64)
	for h.gs[0].g.monotonicFrameTime%64 != 0 {
		h.frame()
	}
	bytesSent = 0
	h.frames(64)
	base := bytesSent
	if watchers != 0 || gate() || watch != 0 {
		t.Fatalf("unwatched: %d broadcast-watchers, gate %v, %d set-watching", watchers, gate(), watch)
	}

	// g1 watching itself: its view gets its OAM table, and it sends nothing more than before:
	hub := g1.g.SpectateHub()
	self, _ := hub.Open(1)
	self.SetPlayer("g1")
	bytesSent = 0
	h.frames(64)
	if watchers != 0 || watch != 0 {
		t.Errorf("watching itself: %d broadcast-watchers, %d set-watching", watchers, watch)
	}
	if bytesSent > base {
		t.Errorf("watching itself: g1 sent %d bytes in 64 frames; %d without its view", bytesSent, base)
	}
	t.Logf("g1 sent %d bytes in 64 frames watching itself, %d without its view", bytesSent, base)
	if !gate() {
		t.Errorf("watching itself: the full OAM gate is off")
	}
	p := hub.Roster().Player("g1")
	if p == nil || len(p.OAM) != 2 || p.OAM[1].B != [5]uint8{0x60, 0x70, 0x80, 0x2B, 0x02} ||
		p.OAMSheets != [4]uint8{0x46, 0x47, 0x48, 0x49} || !p.HUDItemValid || p.HUDItem != 3 {
		t.Fatalf("g1's own view of its OAM: %+v", p)
	}
	self.Close()

	// g2 watching g1:
	g2 := h.gs[1].g
	v, _ := g2.SpectateHub().Open(1)
	v.SetPlayer("g1")
	h.frames(20)
	if g1.g.net.watchers != 1 || !gate() || watchers == 0 {
		t.Fatalf("watched by g2: watchers %d, gate %v, %d broadcast-watchers", g1.g.net.watchers, gate(), watchers)
	}
	if got[1] == 0 || got[2] != 0 {
		t.Fatalf("the OAM table went to %v", got)
	}
	q := g2.SpectateHub().Roster().Player("g1")
	if q == nil || len(q.OAM) != 2 || q.OAM[0].B != [5]uint8{0x30, 0x38, 0x00, 0x2E, 0x02} || q.OAMAt.IsZero() ||
		q.OAMSheets != [4]uint8{0x46, 0x47, 0x48, 0x49} || !q.HUDItemValid || q.HUDItem != 3 ||
		q.DropSlots != [underworldmap.DropSlotsMax]uint8{5: 0x09} {
		t.Fatalf("g2's view of g1's OAM: %+v", q)
	}
	// g1 selects the bow, and the room's graphics reload empties the slots:
	g1item, g1drop = 1, 0
	h.frames(4)
	if q := g2.SpectateHub().Roster().Player("g1"); q == nil || q.HUDItem != 1 ||
		q.DropSlots != [underworldmap.DropSlotsMax]uint8{} {
		t.Fatalf("g2's view of g1's item and slots after they changed: %+v", q)
	}
	// unchanged, it's sent again every fullOAMRefresh frames:
	n := watchers
	h.frames(4 * fullOAMRefresh)
	if d := watchers - n; d < 3 || d > 5 {
		t.Errorf("an unchanged OAM table sent %d times in %d frames", d, 4*fullOAMRefresh)
	}

	// g2 stops watching:
	v.Close()
	h.frames(10)
	n = watchers
	h.frames(20)
	if g1.g.net.watchers != 0 || gate() || watchers != n {
		t.Errorf("unwatched again: watchers %d, gate %v, %d broadcast-watchers", g1.g.net.watchers, gate(), watchers-n)
	}
}

// A watched player's item menu and text state go to its watchers alone, and to a view of its own without being sent;
// the message a choice is made in comes with the choice.
func TestMenuState_OnlyWhileWatched(t *testing.T) {
	h := newSpectatorScenario(t, false)
	h.inRoom(0, rmRoom)
	h.inRoom(1, rmOtherRoom)
	h.inArea(2, 0x1E)
	for i := range h.gs {
		h.gs[i].g.SetTTL(h.gs[i].g.local, 255)
	}
	g1 := h.gs[0]
	// g1 in its item menu, then in a message and its choice:
	var module, sub uint8 = 0x0E, 0x01
	text := make([]byte, 0x25)
	var extra func()
	g1.beforeEmulate = func() {
		e := g1.e
		if extra != nil {
			extra()
		}
		e.WRAM[0x10], e.WRAM[0x11] = module, sub
		copy(e.WRAM[0x0200:], []byte{4, 0, 3, 0, 0, 0, 0, 0x21})
		e.WRAM[0x040C] = 0xFF
		copy(e.WRAM[0x1CD0:], text)
		// the player's name, one character and blanks as the JP version keeps it:
		copy(e.WRAM[0xF3D9:], []byte{0x00, 0x00, 0x8C, 0x01, 0x8C, 0x01, 0x8C, 0x01})
	}
	sent := 0
	got := map[int]int{}
	h.s.onDeliver = func(from, to int, pkt []byte) {
		if m, err := protocol05.Decode(pkt); err == nil && from == 0 && m.Kind == protocol05.RelayAll {
			if hasMessage(m.Data, MsgMenuState) {
				got[to]++
			}
		}
	}
	h.s.onRequest = func(from int, pkt []byte) {
		if q, err := protocol05.DecodeRequest(pkt); err == nil && from == 0 && hasMessage(q.Data, MsgMenuState) {
			sent++
		}
	}
	h.frames(64)
	if sent != 0 || len(got) != 0 {
		t.Fatalf("unwatched: %d packets with a menu state sent, relayed to %v", sent, got)
	}

	// g1 watching itself: its view gets its menu state without sending it:
	hub := g1.g.SpectateHub()
	self, _ := hub.Open(1)
	self.SetPlayer("g1")
	h.frames(16)
	if sent != 0 {
		t.Errorf("watching itself: %d packets with a menu state sent", sent)
	}
	p := hub.Roster().Player("g1")
	if p == nil || p.Menu == nil || p.Menu.ItemAt.IsZero() || p.Menu.Item[0] != 4 || p.Menu.Item[2] != 3 ||
		p.Menu.Item[7] != 0x21 || p.Menu.Dungeon != 0x00FF {
		t.Fatalf("g1's own view of its item menu: %+v", p)
	}
	self.Close()

	// g2 watching g1:
	g2 := h.gs[1].g
	v, _ := g2.SpectateHub().Open(1)
	v.SetPlayer("g1")
	h.frames(20)
	if got[1] == 0 || got[2] != 0 {
		t.Fatalf("the menu state went to %v", got)
	}
	q := g2.SpectateHub().Roster().Player("g1")
	if q == nil || q.Menu == nil || q.Menu.Item[0] != 4 || q.Menu.Item[2] != 3 {
		t.Fatalf("g2's view of g1's item menu: %+v", q)
	}
	// unchanged but for the flashing circle's timer, it's sent again every menuRefresh frames only:
	n := got[1]
	h.frames(2 * menuRefresh)
	if d := got[1] - n; d < 1 || d > 3 {
		t.Errorf("an unchanged item menu sent %d times in %d frames", d, 2*menuRefresh)
	}

	// a message drawn (render state 3), then the choice made (another message):
	module, sub = 0x0E, 0x02
	text[0x08], text[0x04] = 1, 3
	binary.LittleEndian.PutUint16(text[0x20:], 0x0088)
	h.frames(10)
	binary.LittleEndian.PutUint16(text[0x20:], 0x0002)
	text[0x18] = 1
	h.frames(10)
	q = g2.SpectateHub().Roster().Player("g1")
	if q == nil || q.Menu == nil || q.Menu.TextAt.IsZero() ||
		binary.LittleEndian.Uint16(q.Menu.Text[0x20:]) != 0x0002 || q.Menu.TextParent != 0x0088 {
		t.Fatalf("g2's view of g1's text: %+v", q.Menu)
	}
	// the name the text shows, which the save data o2 sends the group leaves out:
	if !bytes.Equal(q.SRAM[0x3D9:0x3E1], []byte{0x00, 0x00, 0x8C, 0x01, 0x8C, 0x01, 0x8C, 0x01}) {
		t.Fatalf("g2's view of g1's name: % x", q.SRAM[0x3D9:0x3E1])
	}
	// a randomizer's own text in message 0 (a dungeon item notice), then its flag cleared:
	g1.g.altText, g1.g.altTextOK = underworldmap.AltText{Flag: 0x15035, Buffer: 0x15700}, true
	alt := append(bytes.Repeat([]byte{0x00, 0xD0}, 0x70), 0x7F)
	altFlag := uint8(1)
	extra = func() {
		g1.e.WRAM[0x15035] = altFlag
		copy(g1.e.WRAM[0x15700:], alt)
	}
	binary.LittleEndian.PutUint16(text[0x20:], 0)
	text[0x18] = 0
	h.frames(10)
	q = g2.SpectateHub().Roster().Player("g1")
	if q == nil || q.Menu == nil || !bytes.Equal(q.Menu.TextAlt, alt) {
		t.Fatalf("g2's view of g1's randomizer text: % x", q.Menu.TextAlt)
	}
	altFlag = 0
	h.frames(10)
	if q = g2.SpectateHub().Roster().Player("g1"); q.Menu.TextAlt != nil {
		t.Fatalf("g2's view of g1's randomizer text with its flag cleared: % x", q.Menu.TextAlt)
	}
	extra = nil
	// the file select: its cursors and the save files from the cart's SRAM:
	module, sub = 0x01, 0x05
	extra = func() {
		e := g1.e
		// (the frame counter, which the game's main loop counts in any module):
		e.WRAM[0x1A]++
		e.WRAM[0xC8] = 2
		copy(e.SRAM[0x500+0x3D9:], []byte{0x10, 0, 0x11, 0})
		e.SRAM[0x500+0x3E5], e.SRAM[0x500+0x3E6] = 0xAA, 0x55
	}
	h.frames(40)
	q = g2.SpectateHub().Roster().Player("g1")
	if q == nil || q.Module != 0x01 || q.SubModule != 0x05 || q.InGame || q.Menu == nil || q.Menu.FileSelectAt.IsZero() || q.Menu.Cursors[0] != 2 ||
		q.Menu.SaveFilesAt.IsZero() || q.Menu.SaveFiles[0x500+0x3D9] != 0x10 || q.Menu.SaveFiles[0x500+0x3E6] != 0x55 {
		t.Fatalf("g2's view of g1's file select: module $%02x $%02x in game %v; cursors % x at %v; save files at %v, % x", q.Module, q.SubModule, q.InGame, q.Menu.Cursors, q.Menu.FileSelectAt, q.Menu.SaveFilesAt, q.Menu.SaveFiles[0x500+0x3D9:0x500+0x3E7])
	}
	extra = nil
	module, sub = 0x0E, 0x02

	// the text's progress alone is sent at most every menuTextEvery frames:
	n = got[1]
	for i := 0; i < 32; i++ {
		binary.LittleEndian.PutUint16(text[0x09:], uint16(i))
		h.frame()
	}
	if d := got[1] - n; d < 32/menuTextEvery-2 || d > 32/menuTextEvery+2 {
		t.Errorf("the text's progress sent %d times in 32 frames", d)
	}

	v.Close()
	h.frames(10)
	n = got[1]
	h.frames(20)
	if got[1] != n {
		t.Errorf("unwatched again: %d menu states relayed", got[1]-n)
	}
}

// hasMessage reports whether game packet data (a frame byte, then messages, each its type and its length) has a
// message of type t. Matching the type's byte anywhere in the packet would also find it in other messages' bodies.
func hasMessage(data []byte, t MessageType) bool {
	for o := 1; o < len(data); {
		mt := MessageType(data[o])
		o++
		n, w, ok := readMsgLen(data[o:])
		if !ok || o+w+n > len(data) {
			return false
		}
		if mt == t {
			return true
		}
		o += w + n
	}
	return false
}

// After a game over, a watcher sees the message choosing where to start ($1B), not the game over's options: o2's frame
// time stops in the modules that aren't synced, and stopped on a cycle of SRAM reads it read the text (and the file
// select) no more. The game over goes on for 0 to 7 frames before loading, so the frame time stops on each cycle.
func TestMenuState_SpawnSelectAfterGameOver(t *testing.T) {
	for k := 0; k < 8; k++ {
		t.Run(fmt.Sprint(k), func(t *testing.T) {
			h := newSpectatorScenario(t, false)
			h.inRoom(0, rmRoom)
			h.inRoom(1, rmOtherRoom)
			h.inArea(2, 0x1E)
			for i := range h.gs {
				h.gs[i].g.SetTTL(h.gs[i].g.local, 255)
			}
			g1 := h.gs[0]
			// the game over's options: message 3, drawn:
			var module, sub uint8 = 0x12, 0x09
			text := make([]byte, 0x25)
			text[0x08], text[0x04] = 1, 3
			binary.LittleEndian.PutUint16(text[0x20:], 0x0003)
			g1.beforeEmulate = func() {
				e := g1.e
				e.WRAM[0x10], e.WRAM[0x11] = module, sub
				e.WRAM[0x1A]++
				copy(e.WRAM[0x1CD0:], text)
			}
			g2 := h.gs[1].g
			v, _ := g2.SpectateHub().Open(1)
			v.SetPlayer("g1")
			h.frames(30 + k)
			seen := func() (uint8, uint16) {
				q := g2.SpectateHub().Roster().Player("g1")
				if q == nil || q.Menu == nil {
					t.Fatalf("g2 has no menu state of g1")
				}
				return uint8(q.Module), binary.LittleEndian.Uint16(q.Menu.Text[0x20:])
			}
			if m, msg := seen(); m != 0x12 || msg != 0x0003 {
				t.Fatalf("the game over: module $%02x, message $%04x", m, msg)
			}
			// loading, then choosing where to start (message $184):
			module, sub = 0x05, 0x00
			h.frames(20)
			module, sub = 0x1B, 0x02
			binary.LittleEndian.PutUint16(text[0x20:], 0x0184)
			h.frames(30)
			if m, msg := seen(); m != 0x1B || msg != 0x0184 {
				t.Fatalf("choosing where to start: module $%02x, message $%04x", m, msg)
			}
		})
	}
}
