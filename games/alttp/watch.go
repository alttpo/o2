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

// Frame-synchronous reads with memory watches, on devices that support them (snes.ReadWatcher: an FX Pak Pro with
// the USB protocol extensions, or an emulator of one).
//
// Without a watch, sendReads polls: every 8 msec it submits the reads readMainComplete asked for, so several reads
// can land in the same game frame (readMainComplete then ignores all but the first) and frames can be missed. A
// watch instead has the device read once the frame's work is done: the patch counts the frames done at the end of
// preMain (rtmFrameDone), and two watches, the lanes, fire on that counter:
//
//   - the frame lane, on every frame: the reads readMainComplete asks for (queueReads' WRAM and menu reads, the
//     update check, the main read);
//   - the cycle lane, on every 8th frame (the counter's low cycleBits bits at cyclePhase): the SRAM cycle
//     (enqueueSRAMRead), which polling reads instead of the WRAM reads every 8th frame.
//
// The device sends both events of a cycle frame in the same pass; the frame lane's waits for the cycle lane's of the
// same counter value, and the game gets both in one batch, as if read together.
//
// The reads change from frame to frame (by module, area, an update check), while a watch reads a fixed list;
// registering it again costs a round trip and may miss a frame. So each lane reads a union of the lists seen
// recently, and each event hands the game exactly the reads it asked for, cut out of the union. When a list needs a
// read its lane's union does not cover, that frame's reads are submitted the ordinary way at once and the watches are
// registered again with the union grown to cover them.
//
// The counter is the patch's, so the watches run only while the SNES runs the patched ROM (ROMVerified). Polling
// stays the fallback: sendReads submits reads itself whenever no watch event came for watchStale (no watch, a device
// without them, an unverified ROM, or a SNES not running the game's main loop).

const (
	// the cycle lane fires when the counter's low cycleBits bits equal cyclePhase:
	cycleBits  = 3
	cyclePhase = 7

	// how long the frame lane's event of a cycle frame waits for the cycle lane's; the device sends both in the same
	// pass, at most a frame's worth of data apart:
	watchPairWait = 16 * time.Millisecond

	// how long after the last watch event the polling reads take over again; a few frames:
	watchStale = 100 * time.Millisecond

	// bounds on the unions of both lanes together (both fire on a cycle frame): an FX Pak Pro sends about 9 KiB per
	// frame and has a pool of 256 regions for all its watches. A device that reports smaller limits
	// (snes.WatchLimiter) gets two thirds of its frame budget and half its regions, leaving the rest to other clients
	// and other reads:
	watchMaxBytes   = 6 * 1024
	watchMaxRegions = 128

	// a region no list used for this long is dropped the next time the watches are registered:
	watchRegionUnused = 10 * time.Second

	// wait before registering the watches again after they failed, and between checks for a verified ROM:
	watchRetry   = time.Second
	watchROMWait = 100 * time.Millisecond

	// how often the watch logs its event rate:
	watchStatsEvery = 10 * time.Second
)

// watchCounter is the FX Pak Pro address of the patch's frame done counter:
var watchCounter = runTimingPak + rtmFrameDone

// the lanes; see the package comment above:
const (
	laneFrame = iota
	laneCycle
	laneCount
)

var (
	// errRewatch ends the watches so that they are registered again with different unions.
	errRewatch = errors.New("alttp: watch: reads changed")
	// errROMChanged ends the watches until the ROM is verified again.
	errROMChanged = errors.New("alttp: watch: the ROM is not verified")
)

// watchRegion is one read of a union a watch reads.
type watchRegion struct {
	address  uint32
	size     uint8
	lastUsed time.Time
}

func (r *watchRegion) covers(read *snes.Read) bool {
	return read.Address >= r.address && read.Address+uint32(read.Size) <= r.address+uint32(r.size)
}

// cycleEvent is an event of the cycle lane, for the frame lane's event of the same frame.
type cycleEvent struct {
	value   uint8
	regions []watchRegion
	rsps    []snes.Response
}

// readWatch is the game's memory watch state.
type readWatch struct {
	// the unions of reads the next registration of the watches reads, and their bounds (0: watchMaxRegions and
	// watchMaxBytes):
	mu                   sync.Mutex
	regions              [laneCount][]watchRegion
	maxRegions, maxBytes int

	// whether the SNES runs the patched ROM (Game.ROMVerified, for the watch's goroutines):
	romOK atomic.Bool

	// when the last event came, in UnixNano; 0 when none came since the watches were registered:
	lastEvent atomic.Int64

	// the cycle lane's last event, and a signal for each one stored:
	cycleMu  sync.Mutex
	cycle    *cycleEvent
	cycleSig chan struct{}

	// counts for the debug log:
	events   atomic.Uint64
	skipped  atomic.Uint64 // frames the device counted as skipped
	idle     atomic.Uint64 // events that came while the game had no reads waiting
	misses   atomic.Uint64 // events whose reads the unions did not cover
	unpaired atomic.Uint64 // cycle frames whose cycle lane event did not come in time

	// the counts at the last rate logged; guarded by mu:
	statsAt                                           time.Time
	statsEvents, statsSkipped, statsIdle, statsMisses uint64
}

// logWatchRate logs the watch's event rate every watchStatsEvery.
func (g *Game) logWatchRate(now time.Time) {
	w := &g.watch
	w.mu.Lock()
	defer w.mu.Unlock()
	events, skipped, idle, misses := w.events.Load(), w.skipped.Load(), w.idle.Load(), w.misses.Load()
	if w.statsAt.IsZero() {
		w.statsAt = now
		w.statsEvents, w.statsSkipped, w.statsIdle, w.statsMisses = events, skipped, idle, misses
		return
	}
	elapsed := now.Sub(w.statsAt)
	if elapsed < watchStatsEvery {
		return
	}
	secs := elapsed.Seconds()
	g.log.Printf("alttp: watch: %.1f frames/s, %.1f/s skipped; %.1f/s to the game, %.1f/s without reads waiting, %d not covered, %d cycle events late in all\n",
		float64(events-w.statsEvents)/secs, float64(skipped-w.statsSkipped)/secs,
		float64((events-w.statsEvents)-(idle-w.statsIdle))/secs,
		float64(idle-w.statsIdle)/secs, misses-w.statsMisses, w.unpaired.Load())
	w.statsAt = now
	w.statsEvents, w.statsSkipped, w.statsIdle, w.statsMisses = events, skipped, idle, misses
}

// active reports whether watch events are arriving, so that sendReads leaves the reads to them.
func (w *readWatch) active(now time.Time) bool {
	last := w.lastEvent.Load()
	return last != 0 && now.Sub(time.Unix(0, last)) < watchStale
}

// snapshot returns the unions to register, dropping regions unused for watchRegionUnused.
func (w *readWatch) snapshot(now time.Time) (unions [laneCount][]watchRegion) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for l := range w.regions {
		kept := w.regions[l][:0]
		for _, r := range w.regions[l] {
			if now.Sub(r.lastUsed) < watchRegionUnused {
				kept = append(kept, r)
			}
		}
		w.regions[l] = kept
		unions[l] = append([]watchRegion(nil), kept...)
	}
	return
}

// add grows lane's union to cover reads. A union that would take both lanes over the bounds starts over from reads.
func (w *readWatch) add(lane int, reads []snes.Read, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()

	unions := w.regions
	unions[lane] = appendUncovered(append([]watchRegion(nil), w.regions[lane]...), reads, now)
	if !withinWatchBounds(unions, w.maxRegions, w.maxBytes) {
		unions[lane] = appendUncovered(nil, reads, now)
	}
	w.regions[lane] = unions[lane]
}

// touch marks the regions of lane's union that cover reads as used.
func (w *readWatch) touch(lane int, reads []snes.Read, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := range w.regions[lane] {
		for j := range reads {
			if w.regions[lane][i].covers(&reads[j]) {
				w.regions[lane][i].lastUsed = now
				break
			}
		}
	}
}

// appendUncovered appends to regions each read that none of them covers, and marks those that cover one as used.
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

func withinWatchBounds(unions [laneCount][]watchRegion, maxRegions, maxBytes int) bool {
	if maxRegions <= 0 {
		maxRegions = watchMaxRegions
	}
	if maxBytes <= 0 {
		maxBytes = watchMaxBytes
	}
	n, total := 0, 0
	for _, regions := range unions {
		n += len(regions)
		total += regionBytes(regions)
	}
	return n <= maxRegions && total <= maxBytes
}

// setBounds sets the unions' bounds from the device's limits (0 for unknown).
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
		w.regions = [laneCount][]watchRegion{}
	}
}

// putCycle keeps the cycle lane's event for the frame lane's event of the same frame.
func (w *readWatch) putCycle(e *cycleEvent) {
	w.cycleMu.Lock()
	w.cycle = e
	w.cycleMu.Unlock()
	select {
	case w.cycleSig <- struct{}{}:
	default:
	}
}

// awaitCycle takes the cycle lane's event of the frame the counter is at value, waiting up to watchPairWait for it;
// nil if it did not come.
func (w *readWatch) awaitCycle(value uint8) *cycleEvent {
	timeout := time.NewTimer(watchPairWait)
	defer timeout.Stop()
	for {
		w.cycleMu.Lock()
		e := w.cycle
		if e != nil && e.value == value {
			w.cycle = nil
			w.cycleMu.Unlock()
			return e
		}
		w.cycleMu.Unlock()
		select {
		case <-w.cycleSig:
		case <-timeout.C:
			return nil
		}
	}
}

// watchReads runs the watches on q until ctx ends. It returns at once when q's device can't watch memory.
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
	g.watch.cycleSig = make(chan struct{}, 1)
	g.log.Printf("alttp: watch: reading once per frame with memory watches while the ROM is verified\n")
	defer g.watch.lastEvent.Store(0)

	// the device's auto-save would keep it from the watch for frames at a time (see sramsave.go):
	g.disableSRAMAutoSave(q)
	defer g.forgetSRAMSaver(q)

	for ctx.Err() == nil {
		if !g.watch.romOK.Load() {
			select {
			case <-ctx.Done():
			case <-time.After(watchROMWait):
			}
			continue
		}

		now := time.Now()
		unions := g.watch.snapshot(now)
		if len(unions[laneFrame]) == 0 {
			// start with the main read; the first event grows the union to what the game asks for:
			unions[laneFrame] = appendUncovered(nil, g.enqueueMainRead(nil), now)
		}
		g.log.Printf("alttp: watch: registering %d regions (%d bytes) every frame and %d regions (%d bytes) every %d frames\n",
			len(unions[laneFrame]), regionBytes(unions[laneFrame]),
			len(unions[laneCycle]), regionBytes(unions[laneCycle]), 1<<cycleBits)

		err := g.runWatches(ctx, rw, unions)
		g.watch.lastEvent.Store(0)
		if errors.Is(err, errRewatch) || errors.Is(err, errROMChanged) {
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

	g.log.Printf("alttp: watch: stopped after %d events (%d skipped, %d without reads waiting, %d with reads not covered)\n",
		g.watch.events.Load(), g.watch.skipped.Load(), g.watch.idle.Load(), g.watch.misses.Load())
}

// runWatches runs the lanes' watches until one of them ends, and returns why.
func (g *Game) runWatches(ctx context.Context, rw snes.ReadWatcher, unions [laneCount][]watchRegion) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ended := make(chan error, laneCount)
	frame, cycle := unions[laneFrame], unions[laneCycle]
	go func() {
		ended <- rw.WatchReads(ctx, watchCounter, 0, 0, regionReads(frame),
			func(value uint8, rsps []snes.Response, skipped uint32) error {
				return g.watchDeliver(frame, len(cycle) > 0, value, rsps, skipped)
			})
	}()
	n := 1
	if len(cycle) > 0 {
		n++
		go func() {
			ended <- rw.WatchReads(ctx, watchCounter, cycleBits, cyclePhase, regionReads(cycle),
				func(value uint8, rsps []snes.Response, _ uint32) error {
					g.watch.putCycle(&cycleEvent{value: value, regions: cycle, rsps: rsps})
					return nil
				})
		}()
	}
	err := <-ended
	cancel()
	for i := 1; i < n; i++ {
		<-ended
	}
	return err
}

func regionBytes(regions []watchRegion) (n int) {
	for _, r := range regions {
		n += int(r.size)
	}
	return
}

func regionReads(regions []watchRegion) []snes.Read {
	reads := make([]snes.Read, len(regions))
	for i, r := range regions {
		reads[i] = snes.Read{Address: r.address, Size: r.size}
	}
	return reads
}

// takeWatchReads takes the reads readMainComplete asked for, and on a cycle frame the SRAM cycle's, with whether
// queueReads made them for the watch.
func (g *Game) takeWatchReads(cycleFrame bool) (reads, cycleReads []snes.Read, forWatch bool) {
	reads = g.takeReads()
	g.priorityReadsMu.Lock()
	defer g.priorityReadsMu.Unlock()
	if reads != nil && cycleFrame {
		cycleReads, g.cycleReads = g.cycleReads, nil
	}
	return reads, cycleReads, g.readsForWatch
}

// putCycleReads keeps the SRAM cycle's reads for the next cycle frame, unless new ones were made.
func (g *Game) putCycleReads(reads []snes.Read) {
	g.priorityReadsMu.Lock()
	defer g.priorityReadsMu.Unlock()
	if g.cycleReads == nil {
		g.cycleReads = reads
	}
}

// watchDeliver hands one frame's watch data to the game: the reads it asked for, cut out of the frame lane's union
// regions, and on a cycle frame the SRAM cycle's, cut out of the cycle lane's event of the same frame. cycleLane
// tells whether the cycle lane's watch runs.
func (g *Game) watchDeliver(regions []watchRegion, cycleLane bool, value uint8, rsps []snes.Response, skipped uint32) error {
	if !g.watch.romOK.Load() {
		return errROMChanged
	}
	now := time.Now()
	g.watch.lastEvent.Store(now.UnixNano())
	g.watch.events.Add(1)
	g.watch.skipped.Add(uint64(skipped))
	g.logWatchRate(now)

	if !g.IsRunning() {
		return nil
	}
	// leave the reads queued while backing off after a failed read (the polling path's rule too):
	if g.inReadBackoff(now) {
		return nil
	}

	reads, cycleReads, forWatch := g.takeWatchReads(value&(1<<cycleBits-1) == cyclePhase)
	if reads == nil {
		// the game is still busy with the last frame's reads, or an update awaits its write:
		g.watch.idle.Add(1)
		return nil
	}

	var cycleData [][]byte
	cycleOK := true
	if cycleReads != nil && cycleLane {
		if e := g.watch.awaitCycle(value); e != nil {
			cycleData, cycleOK = cutReads(e.regions, e.rsps, cycleReads)
		} else {
			// read the SRAM cycle on the next cycle frame:
			g.watch.unpaired.Add(1)
			g.putCycleReads(cycleReads)
			cycleReads = nil
		}
	} else if cycleReads != nil {
		cycleOK = false
	}

	data, ok := cutReads(regions, rsps, reads)
	if !ok || !cycleOK {
		// read this frame the ordinary way; reads made for the watch grow its unions, which it then registers:
		g.readSubmit(append(cycleReads, reads...))
		if !forWatch {
			return nil
		}
		g.watch.misses.Add(1)
		if !ok {
			g.watch.add(laneFrame, reads, now)
		}
		if !cycleOK {
			g.watch.add(laneCycle, cycleReads, now)
		}
		return errRewatch
	}

	g.watch.touch(laneFrame, reads, now)
	g.watch.touch(laneCycle, cycleReads, now)
	// the SRAM cycle first, so that the main read stays last:
	completeWith(cycleReads, cycleData)
	completeWith(reads, data)
	g.completeReads(nil)
	return nil
}

// completeWith calls the reads' completions with their data.
func completeWith(reads []snes.Read, data [][]byte) {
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
