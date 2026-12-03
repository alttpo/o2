package underworldmap

import (
	"bytes"
	"testing"
)

// Turtle Rock's star tile room ($07B) has the holes of overlays 15 and 14 drawn by the game's own routine, its star
// tiles are chrs $1ED/$1EE as the room loads them (state 0: $7EBDC0, then $7EBDE0), and a room without the tags has
// no holes.
func TestLoaderHoles(t *testing.T) {
	rom := loaderTestROM(t)
	m, err := Generate(rom, Options{NoImage: true})
	if err != nil {
		t.Fatal(err)
	}
	l := NewLoader(rom)
	s, err := l.LoadRoom(0x07B, m.Rooms[0x07B].Entrance, make([]byte, 0x500))
	if err != nil {
		t.Fatal(err)
	}
	if !s.StarTiles || len(s.Holes[15]) == 0 {
		t.Fatalf("room $07B: star tiles %v, %d tiles in overlay 15", s.StarTiles, len(s.Holes[15]))
	}
	if _, ok := s.Holes[14]; !ok {
		t.Errorf("room $07B: no overlay 14")
	}
	w := l.e.sys.WRAM[:]
	if !bytes.Equal(s.Chr[StarChr*32:(StarChr+1)*32], w[0xBDC0:0xBDE0]) ||
		!bytes.Equal(s.Chr[(StarChr+1)*32:(StarChr+2)*32], w[0xBDE0:0xBE00]) {
		t.Errorf("room $07B: the star tiles' chrs aren't $7EBDC0 and $7EBDE0")
	}
	for _, h := range s.Holes[15] {
		if s.BG[0][h.I] == h.Z {
			t.Fatalf("room $07B: overlay 15's tile $%03x is the room's", h.I)
		}
	}
	var ov Overlay
	s.SetHoles(&ov, 15)
	if h := s.Holes[15][0]; ov[0][int(h.I)] != h.Z {
		t.Errorf("SetHoles doesn't draw the overlay's tiles")
	}
	s2, err := l.LoadRoom(0x012, m.Rooms[0x012].Entrance, make([]byte, 0x500))
	if err != nil || len(s2.Holes) != 0 || s2.StarTiles {
		t.Errorf("room $012: %d overlays, star tiles %v, %v", len(s2.Holes), s2.StarTiles, err)
	}
}
