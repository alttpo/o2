package alttp

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"strings"
	"sync/atomic"
	"time"

	"github.com/alttpo/snes/asm"
	"github.com/alttpo/snes/mapping/lorom"
	"o2/snes"
)

// Run timing: the SNES side. See RUN_TIMING.md for the contract shared with alttpo.
//
// The patch counts every NMI (including lag frames) and every main loop iteration in SRAM, and latches the NMI count
// of the frame the run started in (the first main loop iteration in module $05, Module05_LoadFile) and finished in
// (the first one in module $19, Module19_TriforceRoom, after the start). These are outside of the range the init code
// zeroes, so they keep counting across console resets; clients reset the run by writing 0 to the latches byte.
//
// Optional features of the patch are behind the bits of the gate byte, which the init code zeroes on reset (it is
// next to the latches so that o2 reads them together): with a
// feature's bit clear, its code costs only the test of the bit, so that players who don't use a feature don't get
// lag frames from it.
const (
	runTimingAddr = uint32(0x707000)

	// u24, incremented by the NMI entry hook on every NMI:
	rtmNMIFrames = 0
	// u24, incremented by preMain on every main loop iteration:
	rtmLoopFrames = 3
	// u24, rtmNMIFrames at the start and at the finish:
	rtmStartFrame  = 6
	rtmFinishFrame = 9
	// u8, bit 0: rtmStartFrame is set; bit 1: rtmFinishFrame is set; zeroed by clients:
	rtmLatches = 0x0C
	// u8, the gate byte, written by clients (zeroed by the init code):
	rtmGates = 0x0D
	// u8, incremented at the end of preMain, once the frame's work is done: the counter o2's memory watches fire on
	// (see watch.go):
	rtmFrameDone = 0x0E

	runTimingSize = 0x10
	// the bytes o2 reads:
	runTimingReadSize = rtmGates + 1

	rtmLatchStart  = 0x01
	rtmLatchFinish = 0x02

	// the modules that start and finish the run:
	runStartModule  = 0x05
	runFinishModule = 0x19

	gatesAddr = runTimingAddr + rtmGates
	// frameDoneAddr is the frame done counter; see rtmFrameDone:
	frameDoneAddr = runTimingAddr + rtmFrameDone
	// gateSprites enables copying Link's OAM entries, capturing the local player's effects, drawing remote players
	// and uploading their tiles in NMI (see remotesprites.go):
	gateSprites = uint8(0x01)
	// gateFullOAM enables copying the whole OAM table, while the local player is watched (see fulloam.go):
	gateFullOAM = uint8(0x02)

	// nmiCountHookAddr is in the NMI handler right after it switched to 16-bit registers, where it pushes them:
	nmiCountHookAddr = uint32(0x0080CC)
	// nmiCountHookReturn is the instruction after the ones the hook replaces:
	nmiCountHookReturn = nmiCountHookAddr + 4
)

// the run timing state is between the remote sprites state and the update routine buffers:
const _ = runTimingAddr - (remoteStateAddr + remoteStateSize)
const _ = updateBufAAddr - (runTimingAddr + runTimingSize)

// nmiCountHookExpected is the original code at nmiCountHookAddr: PHA; PHX; PHY; PHD
var nmiCountHookExpected = []byte{0x48, 0xDA, 0x5A, 0x0B}

// nmiCountHookSite checks the code at nmiCountHookAddr. ok is false if it is neither the original code nor a JML (which
// z3randomizer puts there for its own NMI frame counter); chain is the JML's target, which the hook jumps to instead
// of running the original code, or 0 for the original code.
func nmiCountHookSite(rom *snes.ROM) (ok bool, chain uint32) {
	pak, err := lorom.BusAddressToPak(nmiCountHookAddr)
	if err != nil || int(pak)+len(nmiCountHookExpected) > len(rom.Contents) {
		return false, 0
	}
	c := rom.Contents[pak : pak+uint32(len(nmiCountHookExpected))]
	if bytes.Equal(c, nmiCountHookExpected) {
		return true, 0
	}
	if c[0] == 0x5C {
		return true, uint32(c[1]) | uint32(c[2])<<8 | uint32(c[3])<<16
	}
	return false, 0
}

// emitNMICount emits the routine that the NMI handler jumps to with JML from nmiCountHookAddr, with A, X and Y 16-bit
// and any DB and D. It increments the NMI frame counter and then runs the replaced instructions and jumps back, or
// jumps to chain (the routine a randomizer had hooked there, which runs them itself).
//
// It also disables the BG music when asked to (see music.go).
//
// Cycles (cycles_test.go): budget 100, measured 85 with the music setting off when the counter carries into its high byte.
func emitNMICount(a *asm.Emitter, chain, musicReq uint32, musicFbs []musicFallback) {
	a.AssumeREP(0x30)
	a.Label("nmiCount")
	a.PHA()
	emitIncU24(a, runTimingAddr+rtmNMIFrames, "nmiCountHigh")
	if musicReq != 0 {
		a.SEP(0x20)
		emitMusic(a, musicReq, musicFbs)
		a.REP(0x20)
	}
	a.PLA()
	if chain != 0 {
		a.JML(chain)
		return
	}
	a.Comment("the replaced instructions:")
	a.PHA()
	a.PHX()
	a.PHY()
	a.PHD()
	a.JML(nmiCountHookReturn)
}

// emitIncU24 increments the u24 at addr. A must be 16-bit; clobbers A and leaves it 16-bit. label names the skipped
// high byte increment.
func emitIncU24(a *asm.Emitter, addr uint32, label string) {
	a.LDA_long(addr)
	a.INC()
	a.STA_long(addr)
	a.BNE(label)
	a.SEP(0x20)
	a.LDA_long(addr + 2)
	a.INC()
	a.STA_long(addr + 2)
	a.REP(0x20)
	a.Label(label)
}

// emitRunTiming emits preMain's code, run before the module, that counts the main loop iteration and latches the NMI
// frame counter when the run starts or finishes. Called with A and X 8-bit and D = $0000; leaves them 8-bit and
// clobbers A.
//
// Cycles (cycles_test.go): budget 120, measured 40 on most frames and 110 on the frame that latches the start after
// an NMI carried into the counter's high byte.
func emitRunTiming(a *asm.Emitter) {
	a.AssumeSEP(0x30)
	rt := func(o uint32) uint32 { return runTimingAddr + o }
	a.Comment("run timing: count main loop iterations (NMI frames minus these are lag frames):")
	a.REP(0x20)
	emitIncU24(a, rt(rtmLoopFrames), "rtLoopHigh")
	a.SEP(0x20)

	a.Comment("latch the NMI frame counter in the first frame of the start module, then of the finish module:")
	a.LDA_long(rt(rtmLatches))
	a.LSR()
	a.BCS("rtStarted")
	a.LDA_dp(0x10)
	a.CMP_imm8_b(runStartModule)
	a.BNE("rtDone")
	emitLatchNMIFrames(a, rt(rtmStartFrame), "rtStartRead")
	a.LDA_imm8_b(rtmLatchStart)
	a.STA_long(rt(rtmLatches))
	a.BRA("rtDone")

	a.Label("rtStarted")
	a.LSR()
	a.BCS("rtDone")
	a.LDA_dp(0x10)
	a.CMP_imm8_b(runFinishModule)
	a.BNE("rtDone")
	emitLatchNMIFrames(a, rt(rtmFinishFrame), "rtFinishRead")
	a.LDA_imm8_b(rtmLatchStart | rtmLatchFinish)
	a.STA_long(rt(rtmLatches))
	a.Label("rtDone")
}

// emitLatchNMIFrames copies the NMI frame counter to dst. An NMI may increment it between reading its low word and its
// high byte, so it reads the high byte before and after the low word and tries again if it changed. Called with A
// 8-bit; leaves it 8-bit.
func emitLatchNMIFrames(a *asm.Emitter, dst uint32, label string) {
	src := runTimingAddr + rtmNMIFrames
	a.Label(label)
	a.LDA_long(src + 2)
	a.PHA()
	a.REP(0x20)
	a.LDA_long(src)
	a.STA_long(dst)
	a.SEP(0x20)
	a.PLA()
	a.CMP_long(src + 2)
	a.BNE(label)
	a.STA_long(dst + 2)
}

// emitGateTest branches to skip if the gate bit is clear. Called with A 8-bit; clobbers A.
func emitGateTest(a *asm.Emitter, gate uint8, skip string) {
	a.LDA_long(gatesAddr)
	a.AND_imm8_b(gate)
	a.BEQ(skip)
}

// the SNES's frame rate (NTSC) and frame period:
const (
	snesFPS = 60.0988
	// 1 / 60.0988 seconds (the frame is 357,366 master clocks at 21.477 MHz):
	snesFramePeriod = 16639356 * time.Nanosecond
)

const (
	// the samples of the NMI frame counter that frames are mapped to the server clock with:
	rtSampleMax = 32
	// a sample whose frames since the last one are off by more than this from what the wall time predicts starts a
	// new continuous stretch of the counter, once the next sample confirms it:
	rtJumpTolerance = 2 * time.Second
	// the rate is checked over at least this long a stretch:
	rtRateWindow = 10 * time.Second
	// the tolerance of the rate:
	rtRateTolerance = 0.01
	// how often to re-send the gates if they don't read back as written:
	rtGatesRewrite = time.Second
)

// run timing message flags (RUN_TIMING.md):
const (
	rtFlagStarted       = 0x01
	rtFlagFinished      = 0x02
	rtFlagDiscontinuity = 0x04
	rtFlagRate          = 0x08
	rtFlagStateLoad     = 0x10
	rtFlagNoCounter     = 0x20
)

// rtSample is a read of the NMI and main loop frame counters, at the server time the read completed:
type rtSample struct {
	nmi, loop uint32
	at        time.Time
}

// runTimingLocal is the local player's run timing.
type runTimingLocal struct {
	// the gate byte last read from SRAM, and the last one written and when:
	gates            uint8
	gatesOK          bool
	gatesWritten     uint8
	gatesWrittenTime time.Time

	// the last read of the frames and latches, to accept latches only from two identical reads:
	latchRaw   [rtmLatches + 1 - rtmStartFrame]byte
	latchRawOK bool
	// write 0 to the latches; the write is in flight; reads to skip after it completed, which may have been issued
	// before it (they are set by the write's completion, on another goroutine):
	clearLatches bool
	// write the run's start frame and only the start latch, when the SRAM lost them during the run; in flight like a
	// clear:
	restoreStart bool
	clearPending atomic.Bool
	clearSkips   atomic.Int32

	// the samples of the current continuous stretch of the counter, oldest first:
	samples []rtSample
	// a sample that didn't fit the last one, waiting for the next to confirm it:
	candidate   rtSample
	candidateOK bool
	// the first sample of the current stretch; latches from before it can't be mapped to the server clock:
	stretchStart rtSample
	// the start of the window the rate is checked over:
	rateFrom rtSample
	// the loop frame counter advanced while the NMI frame counter didn't: the ROM has no NMI counter:
	noCounter bool

	started, finished       bool
	startFrame, finishFrame uint32
	startAt, finishAt       time.Time
	// the lag frames of the run's earlier stretches of the counter, NMI frames minus loop frames when the current one
	// began (or the run started in it), and the lag frames between the start and the finish:
	lagAcc    uint32
	lagBase   uint32
	lagFrames uint32
	// the gates at the start, and whether they changed since:
	gatesAtStart uint8
	gatesChanged bool

	flags   uint8
	penalty time.Duration

	// when a start in SRAM that couldn't be placed was first seen, while waiting for the others to give the run back
	// (see awaitRunRestore):
	restoreWaitSince time.Time
}

// u24Diff returns b - a for the u24 counters a and b, from -2^23 to 2^23-1.
func u24Diff(a, b uint32) int32 {
	return int32((b-a)<<8) >> 8
}

func u24(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16
}

// framesToDuration converts a frame count to time at the SNES's frame rate.
func framesToDuration(frames int64) time.Duration {
	return time.Duration(frames * int64(snesFramePeriod))
}

// durationToFrames converts a duration to the frames that run in it.
func durationToFrames(d time.Duration) int64 {
	return int64(d) / int64(snesFramePeriod)
}

// frameTime maps an NMI frame of the current stretch to the server clock: reads complete after the frame they saw, so
// the earliest projection of the samples to the same frame is the closest to the true time.
func (r *runTimingLocal) frameTime(frame uint32) (t time.Time, ok bool) {
	if len(r.samples) == 0 {
		return
	}
	for i, s := range r.samples {
		p := s.at.Add(framesToDuration(int64(u24Diff(s.nmi, frame))))
		if i == 0 || p.Before(t) {
			t = p
		}
	}
	return t, true
}

// inRun reports whether the run started and didn't finish.
func (r *runTimingLocal) inRun() bool {
	return r.started && !r.finished
}

// sample adds a read of the counters.
func (r *runTimingLocal) sample(s rtSample) {
	if len(r.samples) == 0 {
		r.startStretch(s)
		return
	}
	last := r.samples[len(r.samples)-1]
	if fits(last, s) {
		r.candidateOK = false
		r.samples = append(r.samples, s)
		if len(r.samples) > rtSampleMax {
			r.samples = r.samples[len(r.samples)-rtSampleMax:]
		}
		r.checkCounter(last, s)
		r.checkRate(s)
		return
	}
	if r.candidateOK && fits(r.candidate, s) {
		// the counter jumped (a savestate load, the SRAM replaced, the console off or paused):
		log.Printf("alttp: run timing: NMI frames jumped from $%06x to $%06x in %v\n", last.nmi, s.nmi, s.at.Sub(last.at))
		if r.inRun() {
			r.flags |= rtFlagDiscontinuity
			// frames that ran faster than the wall time can't be told from a jump; charge what the wall time would
			// have saved, as for fast-forward:
			if d := framesToDuration(int64(u24Diff(last.nmi, r.candidate.nmi))) - r.candidate.at.Sub(last.at); d > rtJumpTolerance {
				r.penalty += d
			}
		}
		r.candidateOK = false
		r.startStretch(r.candidate)
		r.samples = append(r.samples, s)
		return
	}
	// a torn read or the first sample after a jump:
	r.candidate, r.candidateOK = s, true
}

func (r *runTimingLocal) startStretch(s rtSample) {
	r.samples = append(r.samples[:0], s)
	r.stretchStart = s
	r.rateFrom = s
	if r.inRun() {
		// the lag frames counted so far stay; the new stretch's are counted from its own start:
		r.lagAcc = r.lagFrames
		r.lagBase = s.nmi - s.loop
	}
}

// fits reports whether the frames between a and b are about what the wall time between them predicts.
func fits(a, b rtSample) bool {
	frames := framesToDuration(int64(u24Diff(a.nmi, b.nmi)))
	wall := b.at.Sub(a.at)
	d := frames - wall
	return d > -rtJumpTolerance && d < rtJumpTolerance
}

// checkCounter notices a ROM without the NMI frame counter: its main loop counter runs but its NMI counter doesn't.
func (r *runTimingLocal) checkCounter(a, b rtSample) {
	if b.nmi == a.nmi && u24Diff(a.loop, b.loop) > 0 && b.at.Sub(a.at) > 10*snesFramePeriod {
		if !r.noCounter {
			log.Printf("alttp: run timing: the ROM doesn't count NMI frames; timing from module changes only\n")
		}
		r.noCounter = true
	}
}

// checkRate compares the frames with the wall time over the last rtRateWindow during the run, and charges the wall
// time that running fast saved. Running slow can't shorten the wall time, and a console reset (whose boot runs frames
// without NMIs) or a stalled emulator runs slow for a while, so slow windows are only logged.
func (r *runTimingLocal) checkRate(s rtSample) {
	wall := s.at.Sub(r.rateFrom.at)
	if wall < rtRateWindow {
		return
	}
	frames := framesToDuration(int64(u24Diff(r.rateFrom.nmi, s.nmi)))
	r.rateFrom = s
	if !r.inRun() {
		return
	}
	ratio := float64(frames) / float64(wall)
	if ratio > 1+rtRateTolerance {
		log.Printf("alttp: run timing: running %.2f%% fast\n", (ratio-1)*100)
		r.flags |= rtFlagRate
		r.penalty += frames - wall
	} else if ratio < 1-rtRateTolerance {
		log.Printf("alttp: run timing: running %.2f%% slow\n", (1-ratio)*100)
	}
}

// resetRun clears the run and has the latches in SRAM cleared.
func (r *runTimingLocal) resetRun() {
	r.started, r.finished = false, false
	r.startFrame, r.finishFrame = 0, 0
	r.startAt, r.finishAt = time.Time{}, time.Time{}
	r.lagAcc, r.lagBase, r.lagFrames = 0, 0, 0
	r.gatesAtStart, r.gatesChanged = 0, false
	r.flags, r.penalty = 0, 0
	r.latchRawOK = false
	r.clearLatches = true
	r.restoreStart = false
	r.restoreWaitSince = time.Time{}
}

// runTimingPak is the FX Pak Pro address of the run timing state:
var runTimingPak = func() uint32 {
	pak, err := lorom.BusAddressToPak(runTimingAddr)
	if err != nil {
		panic(err)
	}
	return pak
}()

// enqueueRunTimingRead reads the frame counters, the latches and the gate byte.
func (g *Game) enqueueRunTimingRead(q []snes.Read) []snes.Read {
	return g.readEnqueue(q, runTimingPak, runTimingReadSize, nil)
}

// readRunTimingResponse keeps the gate byte, samples the frame counters and accepts the latches. at is the server time
// the read completed, zero if unknown.
func (g *Game) readRunTimingResponse(rsp snes.Response, at time.Time) {
	if rsp.Address != runTimingPak || len(rsp.Data) != runTimingReadSize {
		return
	}
	if !g.ROMVerified {
		return
	}
	r := &g.runTiming
	d := rsp.Data
	r.gates, r.gatesOK = d[rtmGates], true
	if r.inRun() && r.gates != r.gatesAtStart && !r.gatesChanged {
		g.log.Printf("alttp: run timing: gates changed from $%02x to $%02x during the run\n", r.gatesAtStart, r.gates)
		r.gatesChanged = true
	}
	if at.IsZero() {
		return
	}
	s := rtSample{nmi: u24(d[rtmNMIFrames:]), loop: u24(d[rtmLoopFrames:]), at: at}
	r.sample(s)

	var raw [len(r.latchRaw)]byte
	copy(raw[:], d[rtmStartFrame:rtmLatches+1])
	consistent := r.latchRawOK && raw == r.latchRaw
	r.latchRaw, r.latchRawOK = raw, true
	if r.clearLatches || r.restoreStart || r.clearPending.Load() {
		return
	}
	if r.clearSkips.Load() > 0 {
		r.clearSkips.Add(-1)
		r.latchRawOK = false
		return
	}
	if !consistent {
		return
	}

	latches := raw[rtmLatches-rtmStartFrame]
	startFrame := u24(raw[0:])
	finishFrame := u24(raw[rtmFinishFrame-rtmStartFrame:])
	local := g.local
	if !r.started && latches&rtmLatchStart != 0 {
		if latches&rtmLatchFinish != 0 {
			// a finish latched along with a start o2 never saw on its own: SRAM from before the run (fresh SRAM reads
			// $FF everywhere, so both latch bits look set and both frames are $FFFFFF); start over:
			g.log.Printf("alttp: run timing: start and finish latched together (latches $%02x, start $%06x, finish $%06x) before o2 saw the start; clearing\n", latches, startFrame, finishFrame)
			r.clearLatches = true
			return
		}
		startAt, ok := g.latchTime(startFrame, at)
		if !ok {
			if g.awaitRunRestore(at) {
				// the others may have seen the start; if o2 lost it by being restarted, they give it back:
				return
			}
			// latched before o2 saw the counter run (e.g. before o2 connected or across a jump); start over:
			g.log.Printf("alttp: run timing: start latched at NMI frame $%06x before the counter was followed; clearing\n", startFrame)
			r.clearLatches = true
			return
		}
		r.started, r.startFrame, r.startAt = true, startFrame, startAt
		r.lagAcc, r.lagBase = 0, s.nmi-s.loop
		r.gatesAtStart, r.gatesChanged = r.gates, false
		r.flags |= rtFlagStarted
		local.GameStartTime = startAt
		g.shouldUpdatePlayersList = true
		g.sendRunTiming()
		g.PushNotification("game started")
		g.log.Printf("alttp: run timing: started at NMI frame $%06x, %s\n", startFrame, FormatTime(startAt))
	}
	if r.inRun() {
		r.lagFrames = (r.lagAcc + s.nmi - s.loop - r.lagBase) & 0xFFFFFF
		if latches&rtmLatchStart == 0 || startFrame != r.startFrame ||
			(latches&rtmLatchFinish != 0 && finishFrame == r.startFrame) {
			// the SRAM doesn't hold this run's start (the SRAM replaced, or a savestate from before the start or of
			// another run): put it back, so that the patch latches the finish, and a finish latched against another
			// start, or in the start's own frame, isn't taken for this run's:
			g.log.Printf("alttp: run timing: SRAM lost the run's start (latches $%02x, start $%06x); restoring it\n", latches, startFrame)
			r.restoreStart = true
			return
		}
	}
	if r.inRun() && latches&rtmLatchFinish != 0 {
		finishAt, ok := g.latchTime(finishFrame, at)
		if !ok {
			// a jump since the start; the wall time of this read is the best estimate left:
			finishAt = at
			r.flags |= rtFlagDiscontinuity
		}
		r.finished, r.finishFrame, r.finishAt = true, finishFrame, finishAt
		r.flags |= rtFlagFinished
		local.GameFinishTime = finishAt
		g.shouldUpdatePlayersList = true
		g.sendRunTiming()
		g.PushNotification(fmt.Sprintf("game finished in %s", local.FormatTimer(finishAt)))
		g.log.Printf("alttp: run timing: finished at NMI frame $%06x, %s\n", finishFrame, FormatTime(finishAt))
	}
}

// latchTime maps a latched frame to the server clock. at is the time of the read that saw it. Without the NMI counter,
// or for a frame from before the current stretch of the counter, ok is false, except that without the counter the
// latch is taken to have happened at the time of the read.
func (g *Game) latchTime(frame uint32, at time.Time) (t time.Time, ok bool) {
	r := &g.runTiming
	if r.noCounter {
		r.flags |= rtFlagNoCounter
		return at, true
	}
	if len(r.samples) == 0 {
		return
	}
	// within the stretch: not before its first sample (allowing for the reads before it) nor after its last (allowing
	// for the frame advancing while the read was in progress); a rewound counter makes frames from before the jump
	// look like frames after its first sample:
	if u24Diff(r.stretchStart.nmi, frame) < -int32(durationToFrames(rtJumpTolerance)) {
		return
	}
	if u24Diff(r.samples[len(r.samples)-1].nmi, frame) > 2 {
		return
	}
	return r.frameTime(frame)
}

// writeRunTiming writes the gate byte when it differs from what o2 wants, and clears the latches or restores the run's
// start when asked to.
func (g *Game) writeRunTiming(now time.Time) {
	if !g.ROMVerified || g.IsResetting() {
		return
	}
	q := g.getQueue()
	if q == nil {
		return
	}
	r := &g.runTiming

	var writes []snes.Write
	if r.clearLatches {
		writes = append(writes, snes.Write{Address: runTimingPak + rtmLatches, Size: 1, Data: []byte{0}})
	} else if r.restoreStart {
		f := r.startFrame
		// the frame first; the patch only reads the latches:
		writes = append(writes,
			snes.Write{Address: runTimingPak + rtmStartFrame, Size: 3, Data: []byte{uint8(f), uint8(f >> 8), uint8(f >> 16)}},
			snes.Write{Address: runTimingPak + rtmLatches, Size: 1, Data: []byte{rtmLatchStart}},
		)
	}

	want := uint8(0)
	if g.SyncSprites {
		want |= gateSprites
	}
	if g.fullOAMWanted() {
		want |= gateFullOAM
	}
	if r.gatesOK && r.gates != want && (r.gatesWritten != want || now.Sub(r.gatesWrittenTime) >= rtGatesRewrite) {
		if want&^r.gates&gateSprites != 0 {
			// turning the remote sprites on: what remoteFrame last left for the NMI hooks is stale. Clear it first,
			// so that the NMIs before the next remoteFrame upload and skip nothing:
			st := remoteStatePak
			writes = append(writes,
				snes.Write{Address: st + rsNMILen, Size: 4, Data: []byte{0, 0, 0, 0}}, // and rsReplay
				snes.Write{Address: st + rsSkipSlots, Size: 4, Data: []byte{0, 0, 0, 0}},
			)
		}
		writes = append(writes, snes.Write{Address: runTimingPak + rtmGates, Size: 1, Data: []byte{want}})
		r.gatesWritten, r.gatesWrittenTime = want, now
	}
	if len(writes) == 0 {
		return
	}

	clear := r.clearLatches || r.restoreStart
	var done snes.Completion
	if clear {
		r.clearPending.Store(true)
		done = func(cmd snes.Command, err error) {
			// reads issued before the write may still be waiting to be processed:
			r.clearSkips.Store(2)
			r.clearPending.Store(false)
		}
	}
	if err := g.enqueueUnlocked(func() error {
		return q.MakeWriteCommands(writes, done).EnqueueTo(q)
	}); err != nil {
		g.log.Printf("alttp: run timing: error enqueuing snes write: %v\n", err)
		r.clearPending.Store(false)
		return
	}
	if clear {
		r.clearLatches, r.restoreStart = false, false
		r.latchRawOK = false
	}
}

// remoteStatePak is the FX Pak Pro address of the remote sprites state:
var remoteStatePak = remoteTablePak + (remoteStateAddr - remoteTableAddr)

// spritesGated reports whether the patch runs the remote sprites code, as last read from SRAM.
func (g *Game) spritesGated() bool {
	return g.runTiming.gatesOK && g.runTiming.gates&gateSprites != 0
}

// run timing message 0x84 (RUN_TIMING.md):
const (
	runTimingVersion = 1
	// the bytes after the size byte:
	runTimingMessageSize = 1 + 8 + 2 + patchSignatureSize + 1 + 1 + 8 + 8 + 3 + 3 + 3 + 3 + 8 + 3 + 4
)

// runTimingRemote is a player's run timing as last received in message 0x84.
type runTimingRemote struct {
	OK             bool
	Flags          uint8
	ResetID        uint64
	ResetInitiator uint16
	Signature      patchSignature
	Gates          uint8
	GatesChanged   bool
	StartAt        time.Time
	FinishAt       time.Time
	StartFrame     uint32
	FinishFrame    uint32
	NMIFrames      uint32
	LoopFrames     uint32
	SampleAt       time.Time
	LagFrames      uint32
	Penalty        time.Duration

	// the server's stamps of the first messages that reported the start and the finish, for verifying them:
	StartSeenAt  time.Time
	FinishSeenAt time.Time
}

func unixNanoOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func timeOrZero(ns int64) time.Time {
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

func putU24(b *bytes.Buffer, v uint32) {
	b.Write([]byte{byte(v), byte(v >> 8), byte(v >> 16)})
}

// SerializeRunTiming writes message 0x84.
func SerializeRunTiming(w io.Writer, m *runTimingRemote) error {
	var b bytes.Buffer
	b.WriteByte(byte(MsgRunTiming))
	b.WriteByte(runTimingVersion)
	b.WriteByte(runTimingMessageSize)
	b.WriteByte(m.Flags)
	_ = binary.Write(&b, binary.LittleEndian, m.ResetID)
	_ = binary.Write(&b, binary.LittleEndian, m.ResetInitiator)
	b.Write(m.Signature[:])
	b.WriteByte(m.Gates)
	if m.GatesChanged {
		b.WriteByte(1)
	} else {
		b.WriteByte(0)
	}
	_ = binary.Write(&b, binary.LittleEndian, unixNanoOrZero(m.StartAt))
	_ = binary.Write(&b, binary.LittleEndian, unixNanoOrZero(m.FinishAt))
	putU24(&b, m.StartFrame)
	putU24(&b, m.FinishFrame)
	putU24(&b, m.NMIFrames)
	putU24(&b, m.LoopFrames)
	_ = binary.Write(&b, binary.LittleEndian, unixNanoOrZero(m.SampleAt))
	putU24(&b, m.LagFrames)
	ms := m.Penalty.Milliseconds()
	if ms < 0 {
		ms = 0
	} else if ms > 0xFFFFFFFF {
		ms = 0xFFFFFFFF
	}
	_ = binary.Write(&b, binary.LittleEndian, uint32(ms))
	_, err := w.Write(b.Bytes())
	return err
}

// DeserializeRunTiming reads message 0x84 into the player's run timing, and its start and finish into the times the
// players list shows. Versions other than runTimingVersion are skipped.
func (g *Game) DeserializeRunTiming(p *Player, r io.Reader) (err error) {
	var hdr [2]byte
	if _, err = io.ReadFull(r, hdr[:]); err != nil {
		return
	}
	body := make([]byte, hdr[1])
	if _, err = io.ReadFull(r, body); err != nil {
		return
	}
	if hdr[0] != runTimingVersion || len(body) < runTimingMessageSize {
		return nil
	}

	// a player that finalized another group reset than the local player is timing another run:
	key := resetKey{id: binary.LittleEndian.Uint64(body[1:]), initiator: binary.LittleEndian.Uint16(body[9:])}
	if own := g.reset.lastCompleted; !own.isZero() && !key.isZero() && key != own {
		return nil
	}

	m := &p.RunTiming
	shown := runTimingShown(m)
	old := *m
	m.OK = true
	m.Flags = body[0]
	o := 1
	m.ResetID, m.ResetInitiator = key.id, key.initiator
	o += 10
	copy(m.Signature[:], body[o:])
	o += patchSignatureSize
	m.Gates = body[o]
	m.GatesChanged = body[o+1] != 0
	o += 2
	startAt := timeOrZero(int64(binary.LittleEndian.Uint64(body[o:])))
	finishAt := timeOrZero(int64(binary.LittleEndian.Uint64(body[o+8:])))
	o += 16
	m.StartFrame, m.FinishFrame = u24(body[o:]), u24(body[o+3:])
	m.NMIFrames, m.LoopFrames = u24(body[o+6:]), u24(body[o+9:])
	o += 12
	m.SampleAt = timeOrZero(int64(binary.LittleEndian.Uint64(body[o:])))
	o += 8
	m.LagFrames = u24(body[o:])
	o += 3
	m.Penalty = time.Duration(binary.LittleEndian.Uint32(body[o:])) * time.Millisecond

	// a player that was away and lost its state doesn't clear what we saw of its run; it is given it back instead:
	g.keepRunAcrossAbsence(p, &old, m, &startAt, &finishAt)
	if !startAt.IsZero() && m.StartAt.IsZero() {
		p.runName = p.NameF
	}

	if !startAt.IsZero() && m.StartAt.IsZero() {
		m.StartSeenAt = p.lastServerStamp
	}
	if !finishAt.IsZero() && m.FinishAt.IsZero() {
		m.FinishSeenAt = p.lastServerStamp
	}
	if startAt.IsZero() {
		m.StartSeenAt = time.Time{}
	}
	if finishAt.IsZero() {
		m.FinishSeenAt = time.Time{}
	}
	m.StartAt, m.FinishAt = startAt, finishAt
	p.RunVerify.observeRunTiming(p)
	g.observePacing(p, m)
	if reasons := strings.Join(p.RunVerify.verifyReasons(m), "; "); reasons != p.RunVerify.lastReasons || runTimingShown(m) != shown {
		p.RunVerify.lastReasons = reasons
		g.shouldUpdatePlayersList = true
	}

	if !startAt.Equal(p.GameStartTime) || !finishAt.Equal(p.GameFinishTime) {
		p.GameStartTime, p.GameFinishTime = startAt, finishAt
		g.shouldUpdatePlayersList = true
	}
	return nil
}

// runTimingShownFields is what the players list shows of a player's run timing besides its times, or that depends on.
type runTimingShownFields struct {
	ok           bool
	flags        uint8
	signature    patchSignature
	gates        uint8
	gatesChanged bool
	lagFrames    uint32
	penalty      time.Duration
}

func runTimingShown(m *runTimingRemote) runTimingShownFields {
	return runTimingShownFields{m.OK, m.Flags, m.Signature, m.Gates, m.GatesChanged, m.LagFrames, m.Penalty}
}

// localRunTiming makes the local player's message 0x84.
func (g *Game) localRunTiming() *runTimingRemote {
	r := &g.runTiming
	m := &runTimingRemote{
		OK:           true,
		Flags:        r.flags,
		Gates:        r.gates,
		GatesChanged: r.gatesChanged,
		StartAt:      r.startAt,
		FinishAt:     r.finishAt,
		StartFrame:   r.startFrame,
		FinishFrame:  r.finishFrame,
		LagFrames:    r.lagFrames,
		Penalty:      r.penalty,
	}
	if r.noCounter {
		m.Flags |= rtFlagNoCounter
	}
	key := g.reset.lastCompleted
	m.ResetID, m.ResetInitiator = key.id, key.initiator
	if g.ROMVerified {
		m.Signature = g.patchSignature
	}
	if n := len(r.samples); n > 0 {
		s := r.samples[n-1]
		m.NMIFrames, m.LoopFrames, m.SampleAt = s.nmi, s.loop, s.at
	}
	return m
}

// sendRunTiming broadcasts the local player's run timing message.
func (g *Game) sendRunTiming() {
	if g.IsResetting() || g.LocalPlayer().Index() < 0 {
		return
	}
	o := g.makeBroadcastMessage()
	m := g.localRunTiming()
	if err := o.add(func(w io.Writer) error { return SerializeRunTiming(w, m) }); err != nil {
		g.log.Printf("alttp: serialize run timing: %v\n", err)
		return
	}
	g.send(o)
	// the local player's frame pacing is checked on the messages the others check it on:
	g.observePacing(g.local, m)
}

// playerRunTiming returns a player's run timing: the local player's own, else the last received.
func (g *Game) playerRunTiming(p *Player) *runTimingRemote {
	if p == g.local {
		return g.localRunTiming()
	}
	return &p.RunTiming
}

func formatPenalty(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	return fmt.Sprintf("+%.3fs", d.Seconds())
}
