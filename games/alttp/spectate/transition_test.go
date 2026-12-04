package spectate

import (
	"bytes"
	"image"
	"o2/games/alttp/underworldmap"
	"testing"
	"time"
)

func TestLocationAt(t *testing.T) {
	for _, c := range []struct {
		loc  uint32
		x, y int
		want uint32
		ok   bool
	}{
		// rooms on the underworld's 16-wide grid, in the same world:
		{0x010012, 0x480, 0x1F0, 0x010002, true},
		{0x030012, 0x480, 0x1F0, 0x030002, true},
		{0x010104, 0x0900, 0x2300, 0x010114, true},
		{0x010012, -1, 0x100, 0, false},
		{0x010012, 0x2000, 0x100, 0, false},
		// areas on the overworld's 8-wide grid, the parent of a large one, in the dark world too:
		{0x00002C, 0x880, 0xC10, 0x000034, true},
		{0x00002C, 0x100, 0x100, 0x000000, true},
		{0x02005B, 0x900, 0x900, 0x02005B, true},
		{0x00002C, 0x1000, 0x100, 0, false},
		{0x000080, 0x100, 0x100, 0, false},
	} {
		got, ok := locationAt(underworldmap.VanillaAreaLayout, c.loc, image.Pt(c.x, c.y))
		if got != c.want || ok != c.ok {
			t.Errorf("locationAt($%06x, $%x, $%x) = $%06x, %v; want $%06x, %v", c.loc, c.x, c.y, got, ok, c.want, c.ok)
		}
	}
}

func copyLayers(l *underworldmap.Layers) [4][]uint8 {
	return [4][]uint8{
		append([]uint8(nil), l.BG1Lo.Pix...), append([]uint8(nil), l.BG1Hi.Pix...),
		append([]uint8(nil), l.BG2Lo.Pix...), append([]uint8(nil), l.BG2Hi.Pix...),
	}
}

// A player scrolling from the Sanctuary ($12) up into the room above ($02) reports the Sanctuary until the screen
// has scrolled. The view shows the room above in the top of the screen, as that room drawn alone does, and the
// Sanctuary below; both through the entrance the map drew them with, not the player's.
func TestViewScrollingBetweenRooms(t *testing.T) {
	h := NewHub(testROM(t), nil)
	h.SetRoomEntrances(func(room uint16) (uint8, bool) { return 0x02, room == 0x12 || room == 0x02 })
	now := time.Now()
	player := func(loc uint32, sub uint8) (*Roster, *PlayerSnapshot) {
		p := &PlayerSnapshot{Name: "p", InGame: true, Module: 0x07, SubModule: sub, Location: loc, XOffs: 0x480,
			YOffs: 0x180, Updated: now, SRAM: make([]byte, 0x500)}
		return &Roster{Players: []*PlayerSnapshot{p}, Sectors: []uint32{p.Sector()}, MultiSector: true}, p
	}
	// the screen's planes once the room above is loaded too:
	layersOf := func(r *Roster, p *PlayerSnapshot) [4][]uint8 {
		rd := benchRenderer(t, h, r, "p")
		buf := make([]byte, FrameSize)
		deadline := time.Now().Add(20 * time.Second)
		for {
			if s := rd.render(buf, r, "p", now); s != StatusOK {
				t.Fatalf("status %d", s)
			}
			if _, ready, _ := rd.scene(p, 0x010002); ready {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the room above never loaded")
			}
			time.Sleep(time.Millisecond)
		}
		rd.render(buf, r, "p", now)
		return copyLayers(rd.layers)
	}

	scrolling := layersOf(player(0x010012, 0x02))
	above := layersOf(player(0x010002, 0x00))
	sanctuary := layersOf(player(0x010012, 0x00))

	// screen row n shows BG line $181 + n: the room above's to $1FF, then the Sanctuary's:
	split := (0x200 - 0x181) * underworldmap.ViewWidth
	for k := range scrolling {
		if !bytes.Equal(scrolling[k][:split], above[k][:split]) {
			t.Errorf("plane %d: the top of the screen isn't the room above", k)
		}
		if !bytes.Equal(scrolling[k][split:], sanctuary[k][split:]) {
			t.Errorf("plane %d: the bottom of the screen isn't the Sanctuary", k)
		}
	}
	if bytes.Equal(above[2][:split], sanctuary[2][:split]) {
		t.Error("the room above and the Sanctuary's wrap look the same; the test shows nothing")
	}
	// the rooms were loaded through the map's entrance:
	sram := make([]byte, 0x500)
	for _, room := range []uint16{0x12, 0x02} {
		if _, ready, _ := h.loader.Scene(underworldmap.RoomKey(room, 0x02, sram), sram); !ready {
			t.Errorf("room $%02x wasn't loaded through entrance $02", room)
		}
	}
}
