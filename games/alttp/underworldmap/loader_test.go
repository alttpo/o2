package underworldmap

import (
	"bytes"
	"image"
	"os"
	"testing"
	"time"
)

func loaderTestROM(t testing.TB) []byte {
	rom, err := os.ReadFile(testROMs[1])
	if err != nil {
		rom, err = os.ReadFile(testROMs[0])
	}
	if err != nil {
		t.Skip(err)
	}
	return rom
}

// A room or area loaded on its own with a new game's save data is drawn as the map draws it, and the save data
// changes what loads.
func TestLoader(t *testing.T) {
	rom := loaderTestROM(t)
	images := map[uint16]*image.NRGBA{}
	m, err := Generate(rom, Options{NoImage: true, OnRoom: func(r *Room, img *image.NRGBA) {
		c := image.NewNRGBA(img.Rect)
		copy(c.Pix, img.Pix)
		images[r.Room] = c
	}})
	if err != nil {
		t.Fatal(err)
	}
	l := NewLoader(rom)
	sram := make([]byte, 0x500)
	checked := 0
	for _, room := range []uint16{0x012, 0x061, 0x0C9, 0x084, 0x077, 0x104} {
		r := m.Rooms[room]
		if r == nil {
			continue
		}
		s, err := l.LoadRoom(room, r.Entrance, sram)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.renderImage(); !bytes.Equal(got.Pix, images[room].Pix) {
			t.Errorf("room $%03x through entrance $%02x isn't drawn as the map draws it", room, r.Entrance)
		}
		if s.Room != room || s.FullSize != r.FullSize {
			t.Errorf("room $%03x: scene of room $%03x, full size %v; the map's %v", room, s.Room, s.FullSize, r.FullSize)
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("no rooms checked")
	}

	// Link's house's room ($104) loads with its chest opened (room flags bit 4):
	r := m.Rooms[0x104]
	closed, _ := l.LoadRoom(0x104, r.Entrance, sram)
	open := append([]byte(nil), sram...)
	open[0x104*2] = 0x10
	opened, err := l.LoadRoom(0x104, r.Entrance, open)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(closed.renderImage().Pix, opened.renderImage().Pix) {
		t.Errorf("room $104 loads the same with its chest opened")
	}

	areas := map[uint8]*image.NRGBA{}
	if _, err = GenerateOverworld(rom, OverworldOptions{OnArea: func(a *Area, img *image.NRGBA) { areas[a.Area] = img }}); err != nil {
		t.Fatal(err)
	}
	for _, area := range []uint8{0x00, 0x18, 0x2C, 0x5B} {
		s, err := l.LoadArea(area, sram)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.renderImage(); !bytes.Equal(got.Pix, areas[area].Pix) {
			t.Errorf("area $%02x isn't drawn as the map draws it", area)
		}
	}
}

// Scene loads in the background and then keeps the scene.
func TestLoaderMemo(t *testing.T) {
	l := NewLoader(loaderTestROM(t))
	sram := make([]byte, 0x500)
	key := AreaKey(0x18, 0, sram)
	if _, ready, _ := l.Scene(key, sram); ready {
		t.Fatalf("ready before loading")
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		s, ready, err := l.Scene(key, sram)
		if err != nil {
			t.Fatal(err)
		}
		if ready {
			if s == nil || s.W != 128 {
				t.Fatalf("scene %+v", s)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never loaded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// another area's flag doesn't matter, the area's own does:
	other := append([]byte(nil), sram...)
	other[AreaFlagsOffs+0x2C] = 0xFF
	if AreaKey(0x18, 0, other) != key {
		t.Errorf("area $18's key depends on area $2C's flags")
	}
	other[AreaFlagsOffs+0x18] = 0x20
	if AreaKey(0x18, 0, other) == key {
		t.Errorf("area $18's key doesn't depend on its flags")
	}
	// a screen of a large area is its parent:
	if AreaKey(0x19, 0, sram) != key {
		t.Errorf("area $19 isn't area $18")
	}
}

// DrawView shows the part of the scene a screen scrolled to (x, y) shows.
func TestDrawView(t *testing.T) {
	l := NewLoader(loaderTestROM(t))
	sram := make([]byte, 0x500)
	room, err := l.LoadRoom(0x104, 0x00, sram)
	if err != nil {
		t.Fatal(err)
	}
	area, err := l.LoadArea(0x18, sram)
	if err != nil {
		t.Fatal(err)
	}
	// BG2 only, as the map draws areas (a new game's areas have the rain overlay, see TestAreaOverlay):
	noOverlay := *area
	noOverlay.OverlayOn = false
	area = &noOverlay
	for _, tc := range []struct {
		name   string
		s      *Scene
		x, y   int // scroll
		cx, cy int // where that is in the scene's image
	}{
		{"room", room, 0x1000 + 0x0904 + 0x23, 0x2000 + 0x0105, 0x0104 + 0x23, 0x0105},
		{"room wrapping", room, 0x08C0, 0x0360, 0x00C0, 0x0160},
		{"area", area, 0x0000 + 0x0213, 0x0600 + 0x0140, 0x0213, 0x0140},
		{"area edge", area, -0x0010, 0x0600 + 0x0390, -0x0010, 0x0390},
	} {
		full := tc.s.renderImage()
		v := NewViewLayers()
		tc.s.DrawView(v, tc.x, tc.y, nil)
		img := image.NewNRGBA(image.Rect(0, 0, ViewWidth, ViewHeight))
		tc.s.Compose(v, img, 0, 0)
		for y := 0; y < ViewHeight; y++ {
			for x := 0; x < ViewWidth; x++ {
				sx, sy := tc.cx+x, tc.cy+y
				if tc.s.Wrap {
					sx, sy = mod(sx, tc.s.W*8), mod(sy, tc.s.H*8)
				}
				if sx < 0 || sy < 0 || sx >= tc.s.W*8 || sy >= tc.s.H*8 {
					continue
				}
				if got, want := img.NRGBAAt(x, y), full.NRGBAAt(sx, sy); got != want {
					t.Fatalf("%s: (%d,%d) is %v; the scene has %v at (%d,%d)", tc.name, x, y, got, want, sx, sy)
				}
			}
		}
	}
}

func TestCenteredCamera(t *testing.T) {
	area := &Scene{W: 128, H: 128, Origin: image.Pt(0x0000, 0x0600)}
	for _, c := range []struct{ x, y, cx, cy int }{
		// in the middle, centered on Link (x + 8, y + 12):
		{0x0200, 0x0800, 0x0200 + 8 - 128, 0x0800 + 12 - 112},
		// at the top left and bottom right, at the area's scroll limits:
		{0x0010, 0x0610, 0x0000, 0x0600},
		{0x03F0, 0x09F0, 0x0300, 0x0600 + 0x31E},
	} {
		if cx, cy := area.CenteredCamera(c.x, c.y); cx != c.cx || cy != c.cy {
			t.Errorf("area: Link at (%x,%x): camera (%x,%x); want (%x,%x)", c.x, c.y, cx, cy, c.cx, c.cy)
		}
	}
	// room $12 (column 2, row 1): the top left quadrant scrolls over the whole room, the others stay put:
	room := &Scene{W: 64, H: 64, Wrap: true, Room: 0x12, FullSize: [4]uint8{3, 0, 0, 0}}
	for _, c := range []struct{ x, y, cx, cy int }{
		{0x0480, 0x0280, 0x0480 + 8 - 128, 0x0280 + 12 - 112},
		{0x0410, 0x0210, 0x0400, 0x0200},
		// top right quadrant: fixed horizontally, 32 pixels of play vertically:
		{0x0580, 0x0280, 0x0500, 0x0280 + 12 - 112},
		{0x0580, 0x02F0, 0x0500, 0x0200 + 32},
		{0x0580, 0x0210, 0x0500, 0x0200},
		// bottom left:
		{0x0480, 0x0380, 0x0400, 0x0300 + 0x0380 - 0x0300 + 12 - 112},
	} {
		if cx, cy := room.CenteredCamera(c.x, c.y); cx != c.cx || cy != c.cy {
			t.Errorf("room: Link at (%x,%x): camera (%x,%x); want (%x,%x)", c.x, c.y, cx, cy, c.cx, c.cy)
		}
	}
}

// Areas load with their overlay as the player's progress has it: a new game's rain, the forest's canopy, Death
// Mountain's clouds; none in most areas after the rain.
func TestAreaOverlay(t *testing.T) {
	l := NewLoader(loaderTestROM(t))
	newGame := make([]byte, 0x500)
	later := make([]byte, 0x500)
	later[ProgressOffs] = 2
	for _, c := range []struct {
		area uint8
		sram []byte
		on   bool
	}{
		{0x18, newGame, true}, {0x18, later, false}, {0x00, later, true}, {0x03, later, true}, {0x2C, later, false},
	} {
		s, err := l.LoadArea(c.area, c.sram)
		if err != nil {
			t.Fatal(err)
		}
		if s.OverlayOn != c.on {
			t.Errorf("area $%02x, progress %d: overlay %v; want %v", c.area, c.sram[ProgressOffs], s.OverlayOn, c.on)
			continue
		}
		if !c.on {
			continue
		}
		v := NewViewLayers()
		s.DrawView(v, s.Origin.X+0x100, s.Origin.Y+0x100, nil)
		n := 0
		for i := range v.BG1Lo.Pix {
			if v.BG1Lo.Pix[i] != 0 || v.BG1Hi.Pix[i] != 0 {
				n++
			}
		}
		if n == 0 {
			t.Errorf("area $%02x: the overlay draws nothing", c.area)
		}
	}
}

// Rooms and areas keep the 3 frames of their animated BG tiles, the first being what VRAM has after the load, and
// views draw the frame of the game frame they show.
func TestAnimatedTiles(t *testing.T) {
	l := NewLoader(loaderTestROM(t))
	sram := make([]byte, 0x500)
	sram[ProgressOffs] = 2
	area, err := l.LoadArea(0x2C, sram)
	if err != nil {
		t.Fatal(err)
	}
	room, err := l.LoadRoom(0x12, 0x02, sram)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		s     *Scene
		first int
	}{{"area", area, 0x1C0}, {"room", room, 0x1B0}} {
		s := c.s
		if s.AnimChr[0] == nil || s.AnimPeriod != 9 {
			t.Errorf("%s: no animated tiles (period %d)", c.name, s.AnimPeriod)
			continue
		}
		if !bytes.Equal(s.AnimChr[0], s.Chr) {
			t.Errorf("%s: the first frame isn't what VRAM has", c.name)
		}
		o, n := c.first*32, animatedTilesSize
		if bytes.Equal(s.AnimChr[0][o:o+n], s.AnimChr[1][o:o+n]) || bytes.Equal(s.AnimChr[1][o:o+n], s.AnimChr[2][o:o+n]) {
			t.Errorf("%s: the frames are the same", c.name)
		}
		if !bytes.Equal(s.AnimChr[0][:o], s.AnimChr[1][:o]) || !bytes.Equal(s.AnimChr[0][o+n:], s.AnimChr[2][o+n:]) {
			t.Errorf("%s: the frames differ outside the animated tiles", c.name)
		}
		for frame, k := range map[int]int{0: 0, 8: 0, 9: 1, 18: 2, 27: 0} {
			if &s.chrAt(frame)[0] != &s.AnimChr[k][0] {
				t.Errorf("%s: game frame %d doesn't show frame %d", c.name, frame, k)
			}
		}
	}
}

// Rooms with crystal pegs keep the pegs' tiles of the switches' other state, which the game copies from
// LoadAuxiliaryWRAMGraphics' buffer: a room loads with state 0's in VRAM, and state 1 swaps the raised and lowered
// pegs' 4 tiles each.
func TestLoaderPegs(t *testing.T) {
	rom := loaderTestROM(t)
	m, err := Generate(rom, Options{NoImage: true})
	if err != nil {
		t.Fatal(err)
	}
	l := NewLoader(rom)
	r := m.Rooms[0x077]
	if r == nil {
		t.Skip("no room $077")
	}
	s, err := l.LoadRoom(0x077, r.Entrance, make([]byte, 0x500))
	if err != nil {
		t.Fatal(err)
	}
	if s.PegChr[0] == nil {
		t.Fatal("room $077 has no peg tiles")
	}
	o, n := pegChr*32, pegGroup
	a, b := s.Chr[o:o+n], s.Chr[o+n:o+2*n]
	got := s.chrFor(0, 1)
	if bytes.Equal(a, b) || !bytes.Equal(got[o:o+n], b) || !bytes.Equal(got[o+n:o+2*n], a) {
		t.Errorf("state 1 doesn't swap the raised and lowered pegs")
	}
	if !bytes.Equal(got[:o], s.chrFor(0, 0)[:o]) || &s.chrFor(0, 0)[0] != &s.chrAt(0)[0] {
		t.Errorf("state 1 changes other tiles, or state 0 isn't the room's own")
	}
	if s2, err := l.LoadRoom(0x012, m.Rooms[0x012].Entrance, make([]byte, 0x500)); err == nil && s2.PegChr[0] != nil {
		t.Errorf("room $012 has no pegs, yet peg tiles")
	}
}

// A room's objects are drawn as the game draws them: the Sanctuary's priest, Tower of Hera's crystal switches.
func TestLoaderObjects(t *testing.T) {
	rom := loaderTestROM(t)
	m, err := Generate(rom, Options{NoImage: true})
	if err != nil {
		t.Fatal(err)
	}
	l := NewLoader(rom)
	for _, c := range []struct {
		room uint16
		typ  uint8
	}{{0x012, 0x73}, {0x077, SpriteTypeCrystalSwitch}} {
		r := m.Rooms[c.room]
		if r == nil {
			continue
		}
		s, err := l.LoadRoom(c.room, r.Entrance, make([]byte, 0x500))
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		b := s.Bounds()
		for _, o := range s.Objects {
			if o.Type != c.typ {
				t.Errorf("room $%03x: an object of type $%02x", c.room, o.Type)
			}
			if !image.Pt(o.X, o.Y).In(b) {
				t.Errorf("room $%03x: object at (%d, %d), outside the room %v", c.room, o.X, o.Y, b)
			}
			n++
		}
		if n == 0 || len(s.ObjChr) != objectChrSize {
			t.Errorf("room $%03x: %d objects, %d bytes of chrs", c.room, n, len(s.ObjChr))
		}
	}
	if got := CrystalSwitchPalette(0x33, 1); got != 0x35 {
		t.Errorf("crystal switch in state 1: attributes $%02x, want $35", got)
	}
}

// A room's shutters are drawn both ways by the game's OperateShutterDoors: Hyrule Castle's room $002 loads with its
// south shutter closed, and opening it changes that door's 12 tiles; a room without shutters has none.
func TestLoaderShutters(t *testing.T) {
	rom := loaderTestROM(t)
	m, err := Generate(rom, Options{NoImage: true})
	if err != nil {
		t.Fatal(err)
	}
	l := NewLoader(rom)
	s, err := l.LoadRoom(0x002, m.Rooms[0x002].Entrance, make([]byte, 0x500))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Shutters) != 12 {
		t.Fatalf("room $002: %d shutter tiles, want 12", len(s.Shutters))
	}
	for _, st := range s.Shutters {
		if s.BG[st.BG][st.I] != st.Closed || st.Opened == st.Closed {
			t.Errorf("room $002: tile %d/$%03x: loaded $%04x, closed $%04x, open $%04x", st.BG, st.I, s.BG[st.BG][st.I], st.Closed, st.Opened)
		}
	}
	var ov Overlay
	s.SetShutters(&ov, true)
	if st := s.Shutters[0]; ov[st.BG][int(st.I)] != st.Opened {
		t.Errorf("SetShutters open doesn't draw the open tiles")
	}
	if s2, err := l.LoadRoom(0x012, m.Rooms[0x012].Entrance, make([]byte, 0x500)); err != nil || len(s2.Shutters) != 0 {
		t.Errorf("room $012: %d shutter tiles, %v", len(s2.Shutters), err)
	}
}

// The area east of the desert's south half ($3A) leaves the palette group with the desert's sand (aux 2) as the last
// area left it; the desert sets it.
func TestAreaPalKept(t *testing.T) {
	l := NewLoader(loaderTestROM(t))
	for _, c := range []struct {
		area uint8
		kept bool
	}{{0x30, false}, {0x3A, true}} {
		s, err := l.LoadArea(c.area, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.PalKept&PalAux2 != 0; got != c.kept {
			t.Errorf("area $%02x: PalKept %03b; want aux 2 kept %v", c.area, s.PalKept, c.kept)
		}
	}
}

// The special areas load by the part of their area Link is in, as the game enters them, rather than as the area of
// their number less $80 (the Lost Woods for $80).
func TestSpecialAreas(t *testing.T) {
	l := NewLoader(loaderTestROM(t))
	sram := make([]byte, 0x500)
	sram[ProgressOffs] = 2
	woods, err := l.LoadArea(0x00, sram)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		area    uint8
		x       uint16
		room    uint16
		overlay uint8
	}{
		{0x80, 0x0080, 0x180, 0x97}, {0x80, 0x01E0, 0x181, 0x94}, {0x81, 0x029E, 0x182, 0}, {0x88, 0x0080, 0x189, 0x93},
	} {
		key := AreaKey(c.area, c.x, sram)
		if key.N != c.room {
			t.Errorf("area $%02x at x $%04x: room $%03x; want $%03x", c.area, c.x, key.N, c.room)
			continue
		}
		s, err := l.LoadSpecialArea(key.N, sram)
		if err != nil {
			t.Fatal(err)
		}
		if s.Area != c.area || s.OverlayIndex != c.overlay || s.OverlayOn != (c.overlay != 0) {
			t.Errorf("room $%03x: area $%02x overlay $%02x (%v); want $%02x $%02x", c.room, s.Area, s.OverlayIndex,
				s.OverlayOn, c.area, c.overlay)
		}
		if bytes.Equal(u16Bytes(s.Map16[:0x800]), u16Bytes(woods.Map16[:0x800])) {
			t.Errorf("room $%03x: the Lost Woods' map16", c.room)
		}
	}
}

func u16Bytes(w []uint16) []byte {
	b := make([]byte, len(w)*2)
	for i, v := range w {
		b[i*2], b[i*2+1] = byte(v), byte(v>>8)
	}
	return b
}

// The torches a room loads unlit are lit by the game's LightTorch: Turtle Rock's torch puzzle ($0C7) has 4 unlit
// torches, whose lit tiles differ from the room's, and SetTorches draws only those lit.
func TestLoaderTorches(t *testing.T) {
	for _, path := range testROMs {
		rom, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		t.Run(path, func(t *testing.T) {
			m, err := Generate(rom, Options{NoImage: true})
			if err != nil {
				t.Fatal(err)
			}
			s, err := NewLoader(rom).LoadRoom(0x0C7, m.Rooms[0x0C7].Entrance, make([]byte, 0x500))
			if err != nil {
				t.Fatal(err)
			}
			if len(s.Torches) != 4 {
				t.Fatalf("%d torches, want 4", len(s.Torches))
			}
			for i, tt := range s.Torches {
				if tt == nil {
					t.Fatalf("torch %d loads lit", i)
				}
				if s.words16x16(tt.Pos) == tt.Tiles {
					t.Errorf("torch %d: lit tiles %04x are the room's", i, tt.Tiles)
				}
			}
			var ov Overlay
			s.SetTorches(&ov, 0b0010)
			bg := 0
			if s.Torches[1].Pos&0x2000 != 0 {
				bg = 1
			}
			if len(ov[bg]) != 4 || ov[bg][int(s.Torches[1].Pos&0x1FFF)/2] != s.Torches[1].Tiles[0] {
				t.Errorf("SetTorches: %v", ov)
			}
		})
	}
}
