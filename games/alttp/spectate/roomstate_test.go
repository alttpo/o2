package spectate

import (
	"bytes"
	"o2/games/alttp/underworldmap"
	"testing"
	"time"
)

// A view draws the room's objects (Tower of Hera's crystal switches), its pegs and the switches as the player's
// crystal switch state has them, and BG1 with the player's BG1 scroll.
func TestViewCrystalSwitchesAndObjects(t *testing.T) {
	rom := testROM(t)
	m, err := underworldmap.Generate(rom, underworldmap.Options{NoImage: true})
	if err != nil {
		t.Fatal(err)
	}
	const room = 0x077
	r := m.Rooms[room]
	if r == nil {
		t.Skip("no room $077")
	}
	h := NewHub(rom, nil)
	h.SetRoomEntrances(func(n uint16) (uint8, bool) {
		if rr := m.Rooms[n]; rr != nil {
			return rr.Entrance, true
		}
		return 0, false
	})
	s, err := underworldmap.NewLoader(rom).LoadRoom(room, r.Entrance, make([]byte, 0x500))
	if err != nil || len(s.Objects) == 0 {
		t.Fatalf("room $%03x: %d objects, %v", room, len(s.Objects), err)
	}
	o := s.Objects[0]
	now := time.Now()
	p := &PlayerSnapshot{Name: "hera", InGame: true, Module: 0x07, Location: 0x010000 | room, Updated: now,
		SRAM: make([]byte, 0x500), X: uint16(o.X - 8), Y: uint16(o.Y - 12), CrystalValid: true}
	// the screen centered on Link, as the game's camera would have it:
	cx, cy := s.CenteredCamera(int(p.X), int(p.Y))
	p.XOffs, p.YOffs = int16(cx), int16(cy)
	ro := &Roster{Players: []*PlayerSnapshot{p}, Sectors: []uint32{p.Sector()}, MultiSector: true}
	rd := benchRenderer(t, h, ro, p.Name)
	frame := func() []byte {
		buf := make([]byte, FrameSize)
		if st := rd.render(buf, ro, p.Name, now); st != StatusOK {
			t.Fatalf("status %d", st)
		}
		return buf[FrameHeaderSize:]
	}
	state0 := frame()
	p.Crystal = 1
	state1 := frame()
	if bytes.Equal(state0, state1) {
		t.Errorf("the crystal switch state changes nothing")
	}
	p.Crystal = 0
	rd.noObjects = true
	if bytes.Equal(frame(), state0) {
		t.Errorf("no objects drawn")
	}
	rd.noObjects = false
	if !bytes.Equal(frame(), state0) {
		t.Errorf("frames differ for the same state")
	}

	// BG1 ($7E4000) scrolled apart from BG2:
	p.BGOffsValid, p.BG1XOffs, p.BG1YOffs = true, p.XOffs+0x10, p.YOffs
	if bytes.Equal(frame(), state0) {
		t.Errorf("BG1's scroll changes nothing")
	}
	p.BG1XOffs = p.XOffs
	if !bytes.Equal(frame(), state0) {
		t.Errorf("BG1 at BG2's scroll isn't drawn as without BG1's scroll")
	}
}

// A view draws the room's shutters open or closed as the player's room state has them, and as the room loads when
// the state is of another room.
func TestViewShutters(t *testing.T) {
	rom := testROM(t)
	m, err := underworldmap.Generate(rom, underworldmap.Options{NoImage: true})
	if err != nil {
		t.Fatal(err)
	}
	const room = 0x002
	r := m.Rooms[room]
	if r == nil {
		t.Skip("no room $002")
	}
	h := NewHub(rom, nil)
	h.SetRoomEntrances(func(n uint16) (uint8, bool) {
		if rr := m.Rooms[n]; rr != nil {
			return rr.Entrance, true
		}
		return 0, false
	})
	s, err := underworldmap.NewLoader(rom).LoadRoom(room, r.Entrance, make([]byte, 0x500))
	if err != nil || len(s.Shutters) == 0 {
		t.Fatalf("room $%03x: %d shutter tiles, %v", room, len(s.Shutters), err)
	}
	// Link just inside the shutter:
	st := s.Shutters[0]
	x := (room&0xF)*512 + int(st.I%64)*8
	y := (room>>4)*512 + int(st.I/64)*8 - 32
	now := time.Now()
	p := &PlayerSnapshot{Name: "castle", InGame: true, Module: 0x07, Location: 0x010000 | room, Updated: now,
		SRAM: make([]byte, 0x500), X: uint16(x), Y: uint16(y)}
	cx, cy := s.CenteredCamera(int(p.X), int(p.Y))
	p.XOffs, p.YOffs = int16(cx), int16(cy)
	ro := &Roster{Players: []*PlayerSnapshot{p}, Sectors: []uint32{p.Sector()}, MultiSector: true}
	rd := benchRenderer(t, h, ro, p.Name)
	frame := func() []byte {
		buf := make([]byte, FrameSize)
		if st := rd.render(buf, ro, p.Name, now); st != StatusOK {
			t.Fatalf("status %d", st)
		}
		return buf[FrameHeaderSize:]
	}
	loaded := frame()
	p.ShuttersValid, p.ShuttersRoom, p.ShuttersOpen = true, room, false
	if !bytes.Equal(frame(), loaded) {
		t.Errorf("closed shutters aren't drawn as the room loads them")
	}
	p.ShuttersOpen = true
	open := frame()
	if bytes.Equal(open, loaded) {
		t.Errorf("open shutters drawn closed")
	}
	p.ShuttersRoom = room + 1
	if !bytes.Equal(frame(), loaded) {
		t.Errorf("another room's state opens the shutters")
	}
}

// A view draws the holes a player's star tiles opened ($04BA) and the star tiles' chrs swapped ($04BC), only for the
// room the player's star switch state is of.
func TestViewStarTiles(t *testing.T) {
	rom := testROM(t)
	m, err := underworldmap.Generate(rom, underworldmap.Options{NoImage: true})
	if err != nil {
		t.Fatal(err)
	}
	const room = 0x07B
	r := m.Rooms[room]
	if r == nil {
		t.Skip("no room $07B")
	}
	h := NewHub(rom, nil)
	h.SetRoomEntrances(func(n uint16) (uint8, bool) {
		if rr := m.Rooms[n]; rr != nil {
			return rr.Entrance, true
		}
		return 0, false
	})
	s, err := underworldmap.NewLoader(rom).LoadRoom(room, r.Entrance, make([]byte, 0x500))
	if err != nil || len(s.Holes[15]) == 0 || !s.StarTiles {
		t.Fatalf("room $%03x: %d tiles in overlay 15, star tiles %v, %v", room, len(s.Holes[15]), s.StarTiles, err)
	}
	// Link by the first hole:
	ht := s.Holes[15][0]
	x := (room&0xF)*512 + int(ht.I%64)*8
	y := (room>>4)*512 + int(ht.I/64)*8
	now := time.Now()
	p := &PlayerSnapshot{Name: "tr", InGame: true, Module: 0x07, Location: 0x010000 | room, Updated: now,
		SRAM: make([]byte, 0x500), X: uint16(x), Y: uint16(y)}
	cx, cy := s.CenteredCamera(int(p.X), int(p.Y))
	p.XOffs, p.YOffs = int16(cx), int16(cy)
	ro := &Roster{Players: []*PlayerSnapshot{p}, Sectors: []uint32{p.Sector()}, MultiSector: true}
	rd := benchRenderer(t, h, ro, p.Name)
	frame := func() []byte {
		buf := make([]byte, FrameSize)
		if st := rd.render(buf, ro, p.Name, now); st != StatusOK {
			t.Fatalf("status %d", st)
		}
		return buf[FrameHeaderSize:]
	}
	loaded := frame()
	p.StarValid, p.StarRoom, p.StarOverlay = true, room, 15
	holes := frame()
	if bytes.Equal(holes, loaded) {
		t.Errorf("overlay 15's holes aren't drawn")
	}
	p.StarSwapped = true
	if bytes.Equal(frame(), holes) {
		t.Errorf("the star tiles' chrs aren't swapped")
	}
	p.StarRoom = room + 1
	if !bytes.Equal(frame(), loaded) {
		t.Errorf("another room's star switch state changes the room")
	}
}
