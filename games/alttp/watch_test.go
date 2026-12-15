package alttp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"o2/snes"
)

func TestWatchUnion(t *testing.T) {
	now := time.Now()
	reads := []snes.Read{
		{Address: 0xF50010, Size: 0xF0},
		{Address: 0xF50020, Size: 0x10}, // inside the first
		{Address: 0xF50100, Size: 0x36},
		{Address: 0xF50100, Size: 0x36}, // the same again
	}
	regions := appendUncovered(nil, reads, now)
	if len(regions) != 2 {
		t.Fatalf("expected 2 regions; got %+v", regions)
	}

	var w readWatch
	w.add(laneFrame, reads, now)
	w.add(laneFrame, []snes.Read{{Address: 0xF5F280, Size: 0xC0}}, now)
	w.add(laneCycle, []snes.Read{{Address: 0xF5F000, Size: 0xFE}}, now)
	if got := w.snapshot(now); len(got[laneFrame]) != 3 || len(got[laneCycle]) != 1 {
		t.Fatalf("expected the unions to grow to 3 and 1 regions; got %+v", got)
	}

	// regions unused for a while are dropped:
	w.mu.Lock()
	w.regions[laneFrame][2].lastUsed = now.Add(-watchRegionUnused)
	w.mu.Unlock()
	if got := w.snapshot(now); len(got[laneFrame]) != 2 {
		t.Fatalf("expected the unused region dropped; got %+v", got)
	}

	// the bounds hold for both lanes together: a lane's union that would take them over starts over from the new
	// reads, and the other lane's stays:
	big := make([]snes.Read, 0, watchMaxBytes/0xFF)
	for i := 0; i < watchMaxBytes/0xFF; i++ {
		big = append(big, snes.Read{Address: 0xF51000 + uint32(i)*0x100, Size: 0xFF})
	}
	w.add(laneFrame, big, now)
	got := w.snapshot(now)
	if len(got[laneFrame]) != len(big) || len(got[laneCycle]) != 1 {
		t.Fatalf("expected the frame lane to start over from the %d new reads and the cycle lane kept; got %d and %d regions",
			len(big), len(got[laneFrame]), len(got[laneCycle]))
	}
	if withinWatchBounds(got, 0, 0) {
		t.Fatalf("a list over the bounds is kept as it is")
	}
}

func TestReadWatchBounds(t *testing.T) {
	var w readWatch
	// an FX Pak Pro's limits leave the defaults
	w.setBounds(256, 9216)
	if w.maxRegions != watchMaxRegions || w.maxBytes != watchMaxBytes {
		t.Fatalf("FX Pak Pro: %d regions, %d bytes", w.maxRegions, w.maxBytes)
	}
	// a smaller device: half its regions, two thirds of its budget; the unions start over if they no longer fit
	now := time.Now()
	w.add(laneFrame, []snes.Read{{Address: 0xF50000, Size: 0xFF}, {Address: 0xF50100, Size: 0xFF}}, now)
	w.add(laneCycle, []snes.Read{{Address: 0xF50200, Size: 0xFF}}, now)
	w.setBounds(4, 3000)
	if w.maxRegions != 2 || w.maxBytes != 2000 {
		t.Fatalf("small device: %d regions, %d bytes", w.maxRegions, w.maxBytes)
	}
	if got := w.snapshot(now); len(got[laneFrame])+len(got[laneCycle]) != 0 {
		t.Fatalf("expected the unions over the new bounds dropped; got %+v", got)
	}
	// unknown limits: the defaults
	w.setBounds(0, 0)
	if w.maxRegions != watchMaxRegions || w.maxBytes != watchMaxBytes {
		t.Fatalf("unknown: %d regions, %d bytes", w.maxRegions, w.maxBytes)
	}
}

func TestCutReads(t *testing.T) {
	now := time.Now()
	regions := appendUncovered(nil, []snes.Read{{Address: 0xF50010, Size: 0x10}, {Address: 0xF50100, Size: 4}}, now)
	rsps := []snes.Response{
		{Address: 0xF50010, Size: 0x10, Data: []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}},
		{Address: 0xF50100, Size: 4, Data: []byte{0xA0, 0xA1, 0xA2, 0xA3}},
	}

	data, ok := cutReads(regions, rsps, []snes.Read{{Address: 0xF50012, Size: 2}, {Address: 0xF50101, Size: 3}})
	if !ok {
		t.Fatal("expected the reads covered")
	}
	if !bytes.Equal(data[0], []byte{2, 3}) || !bytes.Equal(data[1], []byte{0xA1, 0xA2, 0xA3}) {
		t.Fatalf("unexpected data: % x", data)
	}

	if _, ok = cutReads(regions, rsps, []snes.Read{{Address: 0xF5001F, Size: 2}}); ok {
		t.Fatal("a read past a region's end is not covered")
	}
	if _, ok = cutReads(regions, rsps[:1], []snes.Read{{Address: 0xF50012, Size: 2}}); ok {
		t.Fatal("responses that don't match the regions cover nothing")
	}
}

// watchQueue is a testQueue whose watches read the emulator's WRAM on the frames the test sends.
type watchQueue struct {
	testQueue
	mu         sync.Mutex
	watches    map[*fakeWatch]struct{}
	registered [][]snes.Read // the frame lane's reads at each registration
	changed    chan struct{}
}

type fakeWatch struct {
	bits, phase uint8
	reads       []snes.Read
	frames      chan uint8
}

func newWatchQueue(tq testQueue) *watchQueue {
	return &watchQueue{testQueue: tq, watches: map[*fakeWatch]struct{}{}, changed: make(chan struct{}, 16)}
}

func (q *watchQueue) CanWatchReads() bool { return true }

func (q *watchQueue) WatchReads(ctx context.Context, counter uint32, bits, phase uint8, reads []snes.Read, deliver func(uint8, []snes.Response, uint32) error) error {
	if counter != watchCounter {
		return errors.New("unexpected counter")
	}
	w := &fakeWatch{bits: bits, phase: phase, reads: reads, frames: make(chan uint8, 4)}
	q.mu.Lock()
	q.watches[w] = struct{}{}
	if bits == 0 {
		q.registered = append(q.registered, reads)
	}
	q.mu.Unlock()
	q.changed <- struct{}{}
	defer func() {
		q.mu.Lock()
		delete(q.watches, w)
		q.mu.Unlock()
		q.changed <- struct{}{}
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case value := <-w.frames:
			rsps := make([]snes.Response, len(reads))
			for i, r := range reads {
				rsps[i] = snes.Response{Address: r.Address, Size: r.Size, Data: append([]byte(nil), q.E.WRAM[r.Address-0xF50000:][:r.Size]...)}
			}
			if err := deliver(value, rsps, 0); err != nil {
				return err
			}
		}
	}
}

// waitWatches waits until n watches are registered.
func (q *watchQueue) waitWatches(t *testing.T, n int) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		q.mu.Lock()
		have := len(q.watches)
		q.mu.Unlock()
		if have == n {
			return
		}
		select {
		case <-q.changed:
		case <-timeout:
			t.Fatalf("expected %d watches registered; have %d", n, have)
		}
	}
}

// frame fires the watches that match the counter's value, the cycle lane's first (the device may send either first).
func (q *watchQueue) frame(value uint8) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, bits := range []uint8{cycleBits, 0} {
		for w := range q.watches {
			if w.bits == bits && value&(1<<bits-1) == w.phase {
				w.frames <- value
			}
		}
	}
}

// TestWatchReads_DeliversRequestedReads checks that the watches hand the game exactly the reads it asked for, and the
// SRAM cycle's on cycle frames in the same batch: reads the unions don't cover go out the ordinary way and the
// watches are registered again with them; the next frames come from the watches.
func TestWatchReads_DeliversRequestedReads(t *testing.T) {
	gs, err := createTestGameSync("VT test", "o2player", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	g := gs.g
	g.running.Store(true)
	g.watch.romOK.Store(true)
	q := newWatchQueue(testQueue{E: gs.e})
	g.queue = q

	for i := range gs.e.WRAM[:0x200] {
		gs.e.WRAM[i] = byte(i * 7)
	}
	for i := range gs.e.WRAM[0xF000:0xF100] {
		gs.e.WRAM[0xF000+i] = byte(i * 3)
	}
	request := func() {
		reads := g.readEnqueue(nil, 0xF50100, 0x36, "a")
		reads = g.readEnqueue(reads, 0xF50020, 0x02, "b")
		reads = g.enqueueMainRead(reads)
		g.priorityReadsMu.Lock()
		g.priorityReads = [3][]snes.Read{2: reads}
		g.readsForWatch = true
		if g.cycleReads == nil {
			g.cycleReads = g.readEnqueue(nil, 0xF5F000, 0xFE, "c")
		}
		g.priorityReadsMu.Unlock()
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.watchReads(ctx, q)
	}()

	frames := []struct {
		value   uint8
		watches int  // the watches registered by then
		cycle   bool // whether the SRAM cycle comes with it
	}{
		{1, 1, false},  // the frame lane only has the main read: a miss
		{2, 1, false},  // from the watch
		{7, 1, true},   // the SRAM cycle, but no cycle lane yet: a miss
		{8, 2, false},  // from the watch
		{15, 2, true},  // both lanes, in one batch
		{16, 2, false}, // from the watch
	}
	for _, f := range frames {
		request()
		q.waitWatches(t, f.watches)
		q.frame(f.value)
		var rsps []snes.Response
		select {
		case rsps = <-g.readComplete:
		case <-time.After(5 * time.Second):
			t.Fatalf("frame %d: no reads completed", f.value)
		}
		want := []any{"a", "b", nil}
		if f.cycle {
			want = append([]any{"c"}, want...)
		}
		if len(rsps) != len(want) {
			t.Fatalf("frame %d: expected %d responses; got %d", f.value, len(want), len(rsps))
		}
		for i, rsp := range rsps {
			if rsp.Extra != want[i] {
				t.Errorf("frame %d: response %d is %v; expected %v", f.value, i, rsp.Extra, want[i])
			}
			if wram := gs.e.WRAM[rsp.Address-0xF50000:][:rsp.Size]; !bytes.Equal(rsp.Data, wram) {
				t.Errorf("frame %d: $%06x: % x; expected % x", f.value, rsp.Address, rsp.Data, wram)
			}
		}
	}

	if !g.watch.active(time.Now()) {
		t.Error("the watch should count as active while its events arrive")
	}
	cancel()
	<-done
	if g.watch.active(time.Now()) {
		t.Error("the watch should not count as active once it stopped")
	}

	if len(q.registered) != 3 {
		t.Fatalf("expected the watches registered 3 times; got %d", len(q.registered))
	}
	if len(q.registered[0]) != 1 || len(q.registered[1]) != 3 {
		t.Errorf("expected the main read, then the union of 3 reads; got %d, then %d", len(q.registered[0]), len(q.registered[1]))
	}
	if m := g.watch.misses.Load(); m != 2 {
		t.Errorf("expected 2 misses; got %d", m)
	}
}

// TestWatchReads_WaitsForVerifiedROM checks that the watches, whose counter is the patch's, are registered only while
// the ROM is verified, and end when it no longer is.
func TestWatchReads_WaitsForVerifiedROM(t *testing.T) {
	gs, err := createTestGameSync("VT test", "o2player", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	g := gs.g
	g.running.Store(true)
	q := newWatchQueue(testQueue{E: gs.e})
	g.queue = q

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go g.watchReads(ctx, q)

	time.Sleep(3 * watchROMWait)
	q.mu.Lock()
	n := len(q.registered)
	q.mu.Unlock()
	if n != 0 {
		t.Fatal("watches registered before the ROM was verified")
	}
	g.watch.romOK.Store(true)
	q.waitWatches(t, 1)
	g.watch.romOK.Store(false)
	q.frame(1)
	q.waitWatches(t, 0)
}
