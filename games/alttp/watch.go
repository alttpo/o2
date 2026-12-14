package alttp

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"o2/snes"
	"o2/util"
)

// Frame-synchronous reads with a memory watch, on devices that support them (snes.ReadWatcher: an FX Pak Pro with
// the USB protocol extensions, or an emulator of one).
//
// Without a watch, sendReads polls: every 8 msec it submits the reads readMainComplete asked for, so several reads
// can land in the same game frame (readMainComplete then ignores all but the first) and frames can be missed. A
// watch instead has the device read once per frame, when the frame's logic is done: the main loop clears $12 when it
// has run the frame (NMI sets it again), so the watch fires when $12 changes to 0.
//
// The reads readMainComplete asks for change from frame to frame (by module, area, the SRAM cycle every 8 frames, an
// update check), while a watch reads a fixed list; re-registering it costs a round trip and may miss a frame. So the
// watch reads a union of the lists seen recently, and each event hands the game exactly the reads it asked for, cut
// out of the union. When a list needs a read the union does not cover, that frame's reads are submitted the ordinary
// way at once and the watch is registered again with the union grown to cover them.
//
// The polling path stays as the fallback: sendReads submits reads itself whenever no watch event came for
// watchStale (no watch, a device without them, or a SNES not running the game's main loop, as on a menu).

const (
	// the NMI handshake byte, $7E0012, as an FX Pak Pro address; see the package comment above:
	watchCounter      = 0xF50012
	watchCounterBits  = 1
	watchCounterPhase = 0

	// how long after the last watch event the polling reads take over again; a few frames:
	watchStale = 100 * time.Millisecond

	// bounds on the union of reads the watch reads every frame: an FX Pak Pro sends about 9 KiB per frame and has a
	// pool of 256 regions for all its watches. A device that reports smaller limits (snes.WatchLimiter) gets two
	// thirds of its frame budget and half its regions, leaving the rest to other clients and other reads:
	watchMaxBytes   = 6 * 1024
	watchMaxRegions = 128

	// a region no list used for this long is dropped the next time the watch is registered again:
	watchRegionUnused = 10 * time.Second

	// wait before registering the watch again after it failed:
	watchRetry = time.Second

	// how often the watch logs its event rate:
	watchStatsEvery = 10 * time.Second
)

// errRewatch ends a watch so that it is registered again with a different union.
var errRewatch = errors.New("alttp: watch: reads changed")

// watchRegion is one read of the union a watch reads every frame.
type watchRegion struct {
	address  uint32
	size     uint8
	lastUsed time.Time
}

func (r *watchRegion) covers(read *snes.Read) bool {
	return read.Address >= r.address && read.Address+uint32(read.Size) <= r.address+uint32(r.size)
}

// readWatch is the game's memory watch state.
type readWatch struct {
	// the union of reads the next registration of the watch reads, and its bounds (0: watchMaxRegions and
	// watchMaxBytes):
	mu                   sync.Mutex
	regions              []watchRegion
	maxRegions, maxBytes int

	// when the last event came, in UnixNano; 0 when none came since the watch was registered:
	lastEvent atomic.Int64

	// counts for the debug log:
	events atomic.Uint64
	idle   atomic.Uint64 // events that came while the game had no reads waiting
	misses atomic.Uint64 // events whose reads the union did not cover

	// the counts at the last rate logged; guarded by mu:
	statsAt                             time.Time
	statsEvents, statsIdle, statsMisses uint64
	// the game's frame counter $1A in the last event, and how far it went since the last rate logged; guarded by
	// mu:
	lastFrame   uint8
	lastFrameOK bool
	statsFrames uint64
}

// logWatchRate logs the watch's event rate every watchStatsEvery.
func (g *Game) logWatchRate(now time.Time) {
	w := &g.watch
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.statsAt.IsZero() {
		w.statsAt = now
		w.statsEvents, w.statsIdle, w.statsMisses = w.events.Load(), w.idle.Load(), w.misses.Load()
		return
	}
	elapsed := now.Sub(w.statsAt)
	if elapsed < watchStatsEvery {
		return
	}
	events, idle, misses := w.events.Load(), w.idle.Load(), w.misses.Load()
	secs := elapsed.Seconds()
	g.log.Printf("alttp: watch: %.1f events/s for %.1f game frames/s ($1A); %.1f/s to the game, %.1f/s without reads waiting, %d not covered\n",
		float64(events-w.statsEvents)/secs, float64(w.statsFrames)/secs,
		float64((events-w.statsEvents)-(idle-w.statsIdle))/secs,
		float64(idle-w.statsIdle)/secs, misses-w.statsMisses)
	w.statsFrames = 0
	w.statsAt = now
	w.statsEvents, w.statsIdle, w.statsMisses = events, idle, misses
}

// active reports whether watch events are arriving, so that sendReads leaves the reads to them.
func (w *readWatch) active(now time.Time) bool {
	last := w.lastEvent.Load()
	return last != 0 && now.Sub(time.Unix(0, last)) < watchStale
}

// snapshot returns the union to register, dropping regions unused for watchRegionUnused.
func (w *readWatch) snapshot(now time.Time) []watchRegion {
	w.mu.Lock()
	defer w.mu.Unlock()
	kept := w.regions[:0]
	for _, r := range w.regions {
		if now.Sub(r.lastUsed) < watchRegionUnused {
			kept = append(kept, r)
		}
	}
	w.regions = kept
	return append([]watchRegion(nil), kept...)
}

// add grows the union to cover reads. A union that would exceed the bounds starts over from reads.
func (w *readWatch) add(reads []snes.Read, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()

	grown := append([]watchRegion(nil), w.regions...)
	grown = appendUncovered(grown, reads, now)
	if !withinWatchBounds(grown, w.maxRegions, w.maxBytes) {
		grown = appendUncovered(nil, reads, now)
	}
	w.regions = grown
}

// appendUncovered appends to regions each read that none of them covers.
func appendUncovered(regions []watchRegion, reads []snes.Read, now time.Time) []watchRegion {
	for i := range reads {
		covered := false
		for j := range regions {
			if regions[j].covers(&reads[i]) {
				regions[j].lastUsed = now
				covered = true
				break
			}
		}
		if !covered && reads[i].Size > 0 {
			regions = append(regions, watchRegion{address: reads[i].Address, size: reads[i].Size, lastUsed: now})
		}
	}
	return regions
}

func withinWatchBounds(regions []watchRegion, maxRegions, maxBytes int) bool {
	if maxRegions <= 0 {
		maxRegions = watchMaxRegions
	}
	if maxBytes <= 0 {
		maxBytes = watchMaxBytes
	}
	if len(regions) > maxRegions {
		return false
	}
	total := 0
	for _, r := range regions {
		total += int(r.size)
	}
	return total <= maxBytes
}

// setBounds sets the union's bounds from the device's limits (0 for unknown).
func (w *readWatch) setBounds(maxRegions, frameBudget int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.maxRegions, w.maxBytes = watchMaxRegions, watchMaxBytes
	if maxRegions > 0 {
		w.maxRegions = min(w.maxRegions, max(1, maxRegions/2))
	}
	if frameBudget > 0 {
		w.maxBytes = min(w.maxBytes, max(0xFF, frameBudget*2/3))
	}
	if !withinWatchBounds(w.regions, w.maxRegions, w.maxBytes) {
		w.regions = nil
	}
}

// watchReads runs the watch on q until ctx ends. It returns at once when q's device can't watch memory.
func (g *Game) watchReads(ctx context.Context, q snes.Queue) {
	defer func() {
		if err := recover(); err != nil {
			util.LogPanic(err)
		}
	}()

	rw, ok := q.(snes.ReadWatcher)
	if !ok || !rw.CanWatchReads() {
		return
	}
	if wl, ok := q.(snes.WatchLimiter); ok {
		g.watch.setBounds(wl.WatchLimits())
	} else {
		g.watch.setBounds(0, 0)
	}
	g.log.Printf("alttp: watch: reading once per frame with a memory watch\n")
	defer g.watch.lastEvent.Store(0)

	// the device's auto-save would keep it from the watch for frames at a time (see sramsave.go):
	g.disableSRAMAutoSave(q)
	defer g.forgetSRAMSaver(q)

	for ctx.Err() == nil {
		now := time.Now()
		regions := g.watch.snapshot(now)
		if len(regions) == 0 {
			// start with the main read; the first event grows the union to what the game asks for:
			regions = appendUncovered(nil, g.enqueueMainRead(nil), now)
		}

		reads := make([]snes.Read, len(regions))
		total := 0
		for i, r := range regions {
			reads[i] = snes.Read{Address: r.address, Size: r.size}
			total += int(r.size)
		}
		g.log.Printf("alttp: watch: registering %d regions, %d bytes per frame\n", len(reads), total)

		err := rw.WatchReads(ctx, watchCounter, watchCounterBits, watchCounterPhase, reads,
			func(rsps []snes.Response, _ uint32) error {
				// the device's skip count treats the counter as one that goes up by 1 a frame; $12 goes 0, 1, 0, so
				// it is meaningless here
				return g.watchDeliver(regions, rsps)
			})
		g.watch.lastEvent.Store(0)
		if errors.Is(err, errRewatch) {
			continue
		}
		if ctx.Err() != nil {
			break
		}

		// let the polling reads find out whether the device is gone; try again while the queue stays:
		g.log.Printf("alttp: watch: %v; retrying in %s\n", err, watchRetry)
		select {
		case <-ctx.Done():
		case <-time.After(watchRetry):
		}
	}

	g.log.Printf("alttp: watch: stopped after %d events (%d without reads waiting, %d with reads not covered)\n",
		g.watch.events.Load(), g.watch.idle.Load(), g.watch.misses.Load())
}

// countWatchFrames counts how far the game's frame counter $1A went since the last event, for logWatchRate.
func (g *Game) countWatchFrames(regions []watchRegion, rsps []snes.Response) {
	frame := snes.Read{Address: 0xF5001A, Size: 1}
	data, ok := cutReads(regions, rsps, []snes.Read{frame})
	w := &g.watch
	w.mu.Lock()
	defer w.mu.Unlock()
	if !ok {
		w.lastFrameOK = false
		return
	}
	if w.lastFrameOK {
		w.statsFrames += uint64(data[0][0] - w.lastFrame)
	}
	w.lastFrame, w.lastFrameOK = data[0][0], true
}

// watchDeliver hands one frame's watch data to the game: the reads it asked for, cut out of the union regions.
func (g *Game) watchDeliver(regions []watchRegion, rsps []snes.Response) error {
	now := time.Now()
	g.watch.lastEvent.Store(now.UnixNano())
	g.watch.events.Add(1)
	g.countWatchFrames(regions, rsps)
	g.logWatchRate(now)

	if !g.IsRunning() {
		return nil
	}
	// leave the reads queued while backing off after a failed read (the polling path's rule too):
	if g.inReadBackoff(now) {
		return nil
	}

	reads := g.takeReads()
	if reads == nil {
		// the game is still busy with the last frame's reads, or an update awaits its write:
		g.watch.idle.Add(1)
		return nil
	}

	data, ok := cutReads(regions, rsps, reads)
	if !ok {
		// read this frame the ordinary way, and watch a union that covers these reads from now on:
		g.watch.misses.Add(1)
		g.watch.add(reads, now)
		g.readSubmit(reads)
		return errRewatch
	}

	g.watch.mu.Lock()
	for i := range g.watch.regions {
		for j := range reads {
			if g.watch.regions[i].covers(&reads[j]) {
				g.watch.regions[i].lastUsed = now
				break
			}
		}
	}
	g.watch.mu.Unlock()

	for i := range reads {
		if reads[i].Completion == nil {
			continue
		}
		reads[i].Completion(snes.Response{
			Address: reads[i].Address,
			Size:    reads[i].Size,
			Data:    data[i],
			Extra:   reads[i].Extra,
		})
	}
	g.completeReads(nil)
	return nil
}

// cutReads finds each read's data in the responses to the union regions; ok is false if some read is not covered.
func cutReads(regions []watchRegion, rsps []snes.Response, reads []snes.Read) (data [][]byte, ok bool) {
	if len(rsps) != len(regions) {
		return nil, false
	}
	data = make([][]byte, len(reads))
	for i := range reads {
		found := false
		for j := range regions {
			if !regions[j].covers(&reads[i]) {
				continue
			}
			start := reads[i].Address - regions[j].address
			end := start + uint32(reads[i].Size)
			if end > uint32(len(rsps[j].Data)) {
				continue
			}
			data[i] = rsps[j].Data[start:end]
			found = true
			break
		}
		if !found {
			return nil, false
		}
	}
	return data, true
}
