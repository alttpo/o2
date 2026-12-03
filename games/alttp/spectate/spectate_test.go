package spectate

import (
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"o2/games/alttp/underworldmap"
	"os"
	"sort"
	"sync"
	"testing"
	"time"
)

var testROMs = []string{"../../../../alttp-us.sfc", "../alttp-jp-vanilla.sfc"}

func testROM(t testing.TB) []byte {
	for _, p := range testROMs {
		if rom, err := os.ReadFile(p); err == nil {
			return rom
		}
	}
	t.Skip("no test ROM")
	return nil
}

// a player in Link's house ($104, entrance $00), and one in the overworld's large area $18:
func testRoster(now time.Time) *Roster {
	return &Roster{
		Players: []*PlayerSnapshot{
			{Index: 0, Name: "house", InGame: true, Module: 0x07, Location: 0x010104, XOffs: 0x0900, YOffs: 0x2110,
				Updated: now, SRAM: make([]byte, 0x500)},
			{Index: 1, Name: "field", InGame: true, Module: 0x09, Location: 0x000018, XOffs: 0x0180, YOffs: 0x0700,
				Updated: now, SRAM: make([]byte, 0x500)},
			{Index: 2, Name: "menu", InGame: false, Module: 0x01, Updated: now, SRAM: make([]byte, 0x500)},
		},
		Sectors:     []uint32{0x010104, 0x000018},
		MultiSector: true,
	}
}

type frameLog struct {
	mu     sync.Mutex
	frames [][]byte
}

func (l *frameLog) send(b []byte) error {
	l.mu.Lock()
	l.frames = append(l.frames, append([]byte(nil), b...))
	l.mu.Unlock()
	return nil
}

func (l *frameLog) last() (status uint8, n uint16, pix []byte, count int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.frames) == 0 {
		return 0xFF, 0, nil, 0
	}
	f := l.frames[len(l.frames)-1]
	return f[4], binary.LittleEndian.Uint16(f[5:]), f[FrameHeaderSize:], len(l.frames)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestView(t *testing.T) {
	var mu sync.Mutex
	var watched []string
	h := NewHub(testROM(t), func(names []string) {
		mu.Lock()
		watched = names
		mu.Unlock()
	})
	h.Publish(testRoster(time.Now()))
	v, err := h.Open(1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.Open(1); err != ErrViewOpen {
		t.Fatalf("opened view 1 twice: %v", err)
	}
	if _, err = h.Open(9); err != ErrBadView {
		t.Fatalf("opened view 9: %v", err)
	}

	var log frameLog
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- v.Run(ctx, log.send) }()

	// no player picked:
	waitFor(t, "no-player frame", func() bool { s, _, _, _ := log.last(); return s == StatusNoPlayer })

	v.SetPlayer("house")
	mu.Lock()
	if len(watched) != 1 || watched[0] != "house" {
		t.Errorf("the game was told %v", watched)
	}
	mu.Unlock()
	waitFor(t, "the house", func() bool { s, n, _, _ := log.last(); return s&^StatusStale == StatusOK && n == 0x104 })
	_, _, pix, _ := log.last()
	colors := map[[3]byte]bool{}
	for i := 0; i < len(pix); i += 4 {
		colors[[3]byte{pix[i], pix[i+1], pix[i+2]}] = true
	}
	if len(colors) < 8 {
		t.Errorf("the house is drawn in %d colors", len(colors))
	}

	// nothing changes, so nothing more is sent:
	time.Sleep(50 * time.Millisecond)
	_, _, _, before := log.last()
	time.Sleep(50 * time.Millisecond)
	if _, _, _, after := log.last(); after != before {
		t.Errorf("%d identical frames sent", after-before)
	}

	v.SetPlayer("field")
	waitFor(t, "the field", func() bool { s, n, _, _ := log.last(); return s&^StatusStale == StatusOK && n == 0x18 })
	// in the file select, without its state yet: its title card
	v.SetPlayer("menu")
	waitFor(t, "the file select's title card", func() bool { s, _, _, _ := log.last(); return s == StatusTitleCard })
	v.SetPlayer("gone")
	waitFor(t, "gone", func() bool { s, _, _, _ := log.last(); return s == StatusNoPlayer })

	// a player the server can't put the spectator's sectors in:
	r := testRoster(time.Now())
	r.MultiSector, r.Sectors = false, []uint32{0x010104}
	h.Publish(r)
	v.SetPlayer("field")
	waitFor(t, "needs multi-sector", func() bool { s, _, _, _ := log.last(); return s == StatusNeedsMultiSector })

	cancel()
	<-done
	v.Close()
	mu.Lock()
	if len(watched) != 0 {
		t.Errorf("closed view still watches %v", watched)
	}
	mu.Unlock()
	if _, err = h.Open(1); err != nil {
		t.Errorf("view 1 not free after closing: %v", err)
	}
}

// benchRenderer is a renderer whose scenes are loaded.
func benchRenderer(t testing.TB, h *Hub, r *Roster, name string) *renderer {
	rd := newRenderer(h)
	buf := make([]byte, FrameSize)
	deadline := time.Now().Add(20 * time.Second)
	for rd.render(buf, r, name, time.Now()) == StatusLoading {
		if time.Now().After(deadline) {
			t.Fatalf("%s never loaded", name)
		}
		time.Sleep(time.Millisecond)
	}
	return rd
}

func newViewImage() *image.NRGBA {
	return image.NewNRGBA(image.Rect(0, 0, underworldmap.ViewWidth, underworldmap.ViewHeight))
}

// withSprites adds 3 more players to the house and the field each, and gives everyone Link's 12 sprites.
func withSprites(r *Roster, now time.Time) *Roster {
	for _, name := range []string{"house", "field"} {
		p := r.Player(name)
		for k := 0; k < 3; k++ {
			c := *p
			c.Name = fmt.Sprintf("%s%d", name, k)
			r.Players = append(r.Players, &c)
		}
	}
	for _, p := range r.Players {
		testSprites(p, 0x70, 0x60, 2, now)
		for k := 1; k < 12; k++ {
			p.Sprites = append(p.Sprites, Sprite{B: [5]uint8{uint8(0x60 + k*4), uint8(0x50 + k*2), 0x00, 0x2E, 0x02}})
		}
	}
	return r
}

func BenchmarkFrame(b *testing.B) {
	h := NewHub(testROM(b), nil)
	r := withSprites(testRoster(time.Now()), time.Now())
	for _, name := range []string{"house", "field"} {
		b.Run(name, func(b *testing.B) {
			rd := benchRenderer(b, h, r, name)
			buf := make([]byte, FrameSize)
			p := r.Player(name)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				// scroll a pixel a frame, as a walking player's screen does:
				p.XOffs++
				// the sprites stay fresh:
				rd.render(buf, r, name, p.SpritesAt)
			}
		})
	}
}

// TestEightViewsAt60 renders 8 views at once, as fast as they go, and checks that the 99th percentile frame takes
// less than a 60 Hz frame (16.7 ms). With O2_TIMING_TEST=1, on an otherwise idle machine, it checks for room to spare
// instead: under 4 ms. (`go test ./...` runs other packages' tests on every core at the same time, which alone can
// take the p99 past 4 ms.) It's tried up to 3 times.
func TestEightViewsAt60(t *testing.T) {
	if testing.Short() {
		t.Skip("timing test")
	}
	limit := time.Second / 60
	if os.Getenv("O2_TIMING_TEST") != "" {
		limit = 4 * time.Millisecond
	}
	h := NewHub(testROM(t), nil)
	var p99 time.Duration
	for try := 0; try < 3; try++ {
		var p50 time.Duration
		p50, p99 = eightViews(t, h)
		t.Logf("8 views: p50 %v, p99 %v per frame", p50, p99)
		if p99 <= limit {
			return
		}
	}
	t.Errorf("p99 frame time %v; want under %v", p99, limit)
}

func eightViews(t *testing.T, h *Hub) (p50, p99 time.Duration) {
	base := withSprites(testRoster(time.Now()), time.Now())
	const frames = 240
	var mu sync.Mutex
	var times []time.Duration
	var wg sync.WaitGroup
	for v := 0; v < MaxViews; v++ {
		name := []string{"house", "field"}[v&1]
		// each view its own copy of the roster, so that each scrolls on its own:
		r := &Roster{Sectors: base.Sectors, MultiSector: true}
		for _, p := range base.Players {
			c := *p
			r.Players = append(r.Players, &c)
		}
		rd := benchRenderer(t, h, r, name)
		wg.Add(1)
		go func(rd *renderer, r *Roster, p *PlayerSnapshot, v int) {
			defer wg.Done()
			buf := make([]byte, FrameSize)
			var mine []time.Duration
			for f := 0; f < frames; f++ {
				p.XOffs += int16(v + 1)
				start := time.Now()
				rd.render(buf, r, p.Name, p.SpritesAt)
				rd.changed(buf)
				mine = append(mine, time.Since(start))
			}
			mu.Lock()
			times = append(times, mine...)
			mu.Unlock()
		}(rd, r, r.Player(name), v)
	}
	wg.Wait()
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	return times[len(times)/2], times[len(times)*99/100]
}
