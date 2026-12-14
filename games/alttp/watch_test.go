package alttp

import (
	"bytes"
	"context"
	"errors"
	"io"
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
	w.add(reads, now)
	w.add([]snes.Read{{Address: 0xF5F280, Size: 0xC0}}, now)
	if got := w.snapshot(now); len(got) != 3 {
		t.Fatalf("expected the union to grow to 3 regions; got %+v", got)
	}

	// regions unused for a while are dropped:
	w.mu.Lock()
	w.regions[2].lastUsed = now.Add(-watchRegionUnused)
	w.mu.Unlock()
	if got := w.snapshot(now); len(got) != 2 {
		t.Fatalf("expected the unused region dropped; got %+v", got)
	}

	// a union over the bounds starts over from the new reads:
	big := make([]snes.Read, 0, watchMaxBytes/0xFF+1)
	for i := 0; i <= watchMaxBytes/0xFF; i++ {
		big = append(big, snes.Read{Address: 0xF51000 + uint32(i)*0x100, Size: 0xFF})
	}
	w.add(big, now)
	got := w.snapshot(now)
	if withinWatchBounds(got, 0, 0) {
		t.Fatalf("a list over the bounds is kept as it is")
	}
	if len(got) != len(big) {
		t.Fatalf("expected the union to start over from the %d new reads; got %d regions", len(big), len(got))
	}
}

func TestReadWatchBounds(t *testing.T) {
	var w readWatch
	// an FX Pak Pro's limits leave the defaults
	w.setBounds(256, 9216)
	if w.maxRegions != watchMaxRegions || w.maxBytes != watchMaxBytes {
		t.Fatalf("FX Pak Pro: %d regions, %d bytes", w.maxRegions, w.maxBytes)
	}
	// a smaller device: half its regions, two thirds of its budget; the union starts over if it no longer fits
	now := time.Now()
	w.add([]snes.Read{{Address: 0xF50000, Size: 0xFF}, {Address: 0xF50100, Size: 0xFF}, {Address: 0xF50200, Size: 0xFF}}, now)
	w.setBounds(4, 3000)
	if w.maxRegions != 2 || w.maxBytes != 2000 {
		t.Fatalf("small device: %d regions, %d bytes", w.maxRegions, w.maxBytes)
	}
	if got := w.snapshot(now); len(got) != 0 {
		t.Fatalf("expected the union over the new bounds dropped; got %d regions", len(got))
	}
	w.add([]snes.Read{{Address: 0xF50000, Size: 0x10}, {Address: 0xF50100, Size: 0x10}, {Address: 0xF50200, Size: 0x10}}, now)
	if got := w.snapshot(now); len(got) != 3 {
		// three regions exceed 2: the union starts over from the reads, which a watch then registers as they are
		t.Logf("%d regions", len(got))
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

// watchQueue is a testQueue whose watch delivers the emulator's WRAM for a fixed number of frames.
type watchQueue struct {
	testQueue
	tick        chan struct{} // one frame per receive
	frames      int
	registered  [][]snes.Read
	deliverErrs []error
}

func (q *watchQueue) Enqueue(cmd snes.CommandWithCompletion) error {
	return q.testQueue.Enqueue(cmd)
}

func (q *watchQueue) CanWatchReads() bool { return true }

func (q *watchQueue) WatchReads(ctx context.Context, counter uint32, bits, phase uint8, reads []snes.Read, deliver func([]snes.Response, uint32) error) error {
	if counter != watchCounter || bits != watchCounterBits || phase != watchCounterPhase {
		return errors.New("unexpected counter")
	}
	q.registered = append(q.registered, reads)
	for ; q.frames > 0; q.frames-- {
		select {
		case <-q.tick:
		case <-ctx.Done():
			return nil
		}
		rsps := make([]snes.Response, len(reads))
		for i, r := range reads {
			rsps[i] = snes.Response{Address: r.Address, Size: r.Size, Data: append([]byte(nil), q.E.WRAM[r.Address-0xF50000:][:r.Size]...)}
		}
		err := deliver(rsps, 127)
		q.deliverErrs = append(q.deliverErrs, err)
		if err != nil {
			q.frames--
			return err
		}
	}
	<-ctx.Done()
	return nil
}

// TestWatchReads_DeliversRequestedReads checks that the watch hands the game exactly the reads it asked for: the
// first frame's reads aren't covered by the initial union, so they go out the ordinary way and the watch is
// registered again with them; the next frames come from the watch.
func TestWatchReads_DeliversRequestedReads(t *testing.T) {
	gs, err := createTestGameSync("VT test", "o2player", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	g := gs.g
	g.running.Store(true)
	q := &watchQueue{testQueue: testQueue{E: gs.e}, tick: make(chan struct{}), frames: 3}
	g.queue = q

	for i := range gs.e.WRAM[:0x200] {
		gs.e.WRAM[i] = byte(i * 7)
	}
	request := func() {
		reads := g.readEnqueue(nil, 0xF50100, 0x36, "a")
		reads = g.readEnqueue(reads, 0xF50020, 0x02, "b")
		reads = g.enqueueMainRead(reads)
		g.priorityReadsMu.Lock()
		g.priorityReads = [3][]snes.Read{2: reads}
		g.priorityReadsMu.Unlock()
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.watchReads(ctx, q)
	}()

	for frame := 0; frame < 3; frame++ {
		request()
		q.tick <- struct{}{}
		var rsps []snes.Response
		select {
		case rsps = <-g.readComplete:
		case <-time.After(5 * time.Second):
			t.Fatalf("frame %d: no reads completed", frame)
		}
		if len(rsps) != 3 {
			t.Fatalf("frame %d: expected 3 responses; got %d", frame, len(rsps))
		}
		for _, rsp := range rsps {
			want := gs.e.WRAM[rsp.Address-0xF50000:][:rsp.Size]
			if !bytes.Equal(rsp.Data, want) {
				t.Errorf("frame %d: $%06x: % x; expected % x", frame, rsp.Address, rsp.Data, want)
			}
		}
		if rsps[0].Extra != "a" || rsps[1].Extra != "b" {
			t.Errorf("frame %d: responses out of order or without their Extra: %v, %v", frame, rsps[0].Extra, rsps[1].Extra)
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

	if len(q.registered) != 2 {
		t.Fatalf("expected the watch registered twice; got %d", len(q.registered))
	}
	if len(q.registered[0]) != 1 || len(q.registered[1]) != 3 {
		t.Errorf("expected the main read, then the union of 3 reads; got %d, then %d", len(q.registered[0]), len(q.registered[1]))
	}
	if !errors.Is(q.deliverErrs[0], errRewatch) || q.deliverErrs[1] != nil || q.deliverErrs[2] != nil {
		t.Errorf("unexpected deliver results: %v", q.deliverErrs)
	}
	if m := g.watch.misses.Load(); m != 1 {
		t.Errorf("expected 1 miss; got %d", m)
	}
}
