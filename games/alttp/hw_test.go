package alttp

// Tests of the memory watches against a real FX Pak Pro, or an emulator of one, running a ROM o2 patched: skipped
// unless O2_FXPAK_HW is set, to 1 for the first FX Pak Pro on USB, or to a device URI such as
// fxpaktcp://127.0.0.1:24940. The test patches O2_HW_ROM (default ~/Developer/me/alttpo/alttp-us.sfc), uploads it
// to /o2/hwtest.sfc on the device's card and boots it, so the game running before is gone afterwards.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"o2/snes"
	"o2/snes/snesdevices"
)

var hwDriversOnce sync.Once

// openHWQueue opens the device O2_FXPAK_HW names.
func openHWQueue(t *testing.T) snes.Queue {
	t.Helper()
	dev := os.Getenv("O2_FXPAK_HW")
	if dev == "" {
		t.Skip("O2_FXPAK_HW is not set")
	}
	hwDriversOnce.Do(snesdevices.Init)
	var name string
	var desc snes.DeviceDescriptor
	if dev == "1" {
		name = "fxpakpro"
	} else {
		name = dev[:strings.Index(dev, ":")]
		desc = &snesdevices.DeviceDescriptor{Uri: dev}
	}
	d, ok := snes.DriverByName(name)
	if !ok {
		t.Fatalf("no %s driver", name)
	}
	if desc == nil {
		descs, err := d.Detect()
		if err != nil || len(descs) == 0 {
			t.Fatalf("no FX Pak Pro found: %v", err)
		}
		desc = descs[0]
	}
	q, err := d.Open(desc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Close() })
	return q
}

// hwRun runs cmds on q and waits for them.
func hwRun(t *testing.T, q snes.Queue, cmds snes.CommandSequence) {
	t.Helper()
	done := make(chan error, len(cmds))
	for i := range cmds {
		cmds[i].Completion = func(_ snes.Command, err error) { done <- err }
	}
	if err := cmds.EnqueueTo(q); err != nil {
		t.Fatal(err)
	}
	for range cmds {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(60 * time.Second):
			t.Fatal("command timed out")
		}
	}
}

// hwRead reads size bytes at addr from q.
func hwRead(t *testing.T, q snes.Queue, addr uint32, size uint8) []byte {
	t.Helper()
	var data []byte
	var mu sync.Mutex
	cmds := q.MakeReadCommands([]snes.Read{{Address: addr, Size: size, Completion: func(rsp snes.Response) {
		mu.Lock()
		data = rsp.Data
		mu.Unlock()
	}}}, nil)
	hwRun(t, q, cmds)
	mu.Lock()
	defer mu.Unlock()
	return data
}

// bootPatchedROM patches O2_HW_ROM, boots it on q, and waits for the patch's frame done counter to run.
func bootPatchedROM(t *testing.T, q snes.Queue) {
	t.Helper()
	path := os.Getenv("O2_HW_ROM")
	if path == "" {
		home, _ := os.UserHomeDir()
		path = filepath.Join(home, "Developer", "me", "alttpo", "alttp-us.sfc")
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rom, err := snes.NewROM(filepath.Base(path), contents)
	if err != nil {
		t.Fatal(err)
	}
	if err = NewPatcher(rom).Patch(); err != nil {
		t.Fatal(err)
	}
	rc, ok := q.(snes.ROMControl)
	if !ok {
		t.Fatalf("%T can't upload and boot ROMs", q)
	}
	start := time.Now()
	romPath, cmds := rc.MakeUploadROMCommands("/o2", "hwtest.sfc", rom.Contents)
	hwRun(t, q, cmds)
	t.Logf("uploaded the patched ROM (%d bytes) in %v", len(rom.Contents), time.Since(start))
	hwRun(t, q, rc.MakeBootROMCommands(romPath))

	first := hwRead(t, q, watchCounter, 1)
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if now := hwRead(t, q, watchCounter, 1); len(now) == 1 && len(first) == 1 && now[0] != first[0] {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the patch's frame done counter does not run")
		}
	}
	// the game's boot runs fewer main loops a second for a while:
	time.Sleep(5 * time.Second)
	t.Logf("booted %s; the frame done counter runs", romPath)
}

// TestHW_PatchedWatches boots a patched ROM and checks the two lanes on the frame done counter, first as plain
// watches on the queue (every frame, no skips, the cycle lane's event right after the frame lane's of the same
// frame), then through watchReads with the game's batches (one per frame, the SRAM cycle in the batch of every 8th).
func TestHW_PatchedWatches(t *testing.T) {
	q := openHWQueue(t)
	bootPatchedROM(t, q)
	rw := q.(snes.ReadWatcher)
	if !rw.CanWatchReads() {
		t.Fatal("the device should watch memory")
	}

	t.Run("lanes", func(t *testing.T) {
		// as watchReads does: the patch's counters are in SRAM, so auto-save would write the save file over and over
		// and keep the device from the watches meanwhile:
		if saver, ok := q.(snes.SRAMSaver); ok {
			if err := saver.DisableSRAMAutoSave(); err != nil {
				t.Fatal(err)
			}
		}
		const seconds = 5
		ctx, cancel := context.WithTimeout(context.Background(), seconds*time.Second)
		defer cancel()
		frameReads := []snes.Read{{Address: watchCounter, Size: 1}, {Address: 0xF50010, Size: 0xF0}, {Address: 0xF50100, Size: 0x36}}
		cycleReads := []snes.Read{{Address: watchCounter, Size: 1}, {Address: 0xF5F000, Size: 0xFE}, {Address: 0xF5F0FE, Size: 0xFE},
			{Address: 0xF5F1FC, Size: 0x54}, {Address: 0xF5F280, Size: 0xC0}}

		var mu sync.Mutex
		frameAt := map[uint8]time.Time{}
		var frames, cycles, gaps, notCycle, mismatched, skipped int
		var pairMax time.Duration
		var last uint8
		errs := make(chan error, 2)
		go func() {
			errs <- rw.WatchReads(ctx, watchCounter, 0, 0, frameReads, func(v uint8, rsps []snes.Response, s uint32) error {
				mu.Lock()
				defer mu.Unlock()
				if rsps[0].Data[0] != v {
					mismatched++
				}
				if frames > 0 {
					if v != last+1 {
						gaps++
					}
					skipped += int(s)
				}
				last = v
				frames++
				frameAt[v] = time.Now()
				return nil
			})
		}()
		go func() {
			errs <- rw.WatchReads(ctx, watchCounter, cycleBits, cyclePhase, cycleReads, func(v uint8, rsps []snes.Response, _ uint32) error {
				now := time.Now()
				mu.Lock()
				defer mu.Unlock()
				if v&7 != cyclePhase || rsps[0].Data[0] != v {
					notCycle++
				}
				if at, ok := frameAt[v]; ok && now.Sub(at) > pairMax {
					pairMax = now.Sub(at)
				}
				cycles++
				return nil
			})
		}()
		for i := 0; i < 2; i++ {
			if err := <-errs; err != nil {
				t.Fatalf("WatchReads: %v", err)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		t.Logf("%d frame events (%.1f/s), %d cycle events (%.1f/s); %d gaps, %d skipped, cycle event at most %v after its frame's",
			frames, float64(frames)/seconds, cycles, float64(cycles)/seconds, gaps, skipped, pairMax)
		if frames < 55*seconds {
			t.Errorf("only %d frame events in %d s", frames, seconds)
		}
		if gaps > 0 || skipped > 0 || mismatched > 0 || notCycle > 0 {
			t.Errorf("%d gaps, %d skipped, %d counters not the event's, %d cycle events off phase", gaps, skipped, mismatched, notCycle)
		}
		if want := frames / 8; cycles < want-2 || cycles > want+2 {
			t.Errorf("%d cycle events for %d frames", cycles, frames)
		}
		if pairMax > watchPairWait {
			t.Errorf("a cycle event came %v after its frame's, more than watchPairWait (%v)", pairMax, watchPairWait)
		}
	})

	t.Run("game", func(t *testing.T) {
		gs, err := createTestGameSync("VT test", "o2player", os.Stderr)
		if err != nil {
			t.Fatal(err)
		}
		g := gs.g
		g.running.Store(true)
		g.watch.romOK.Store(true)
		g.queue = q

		request := func() {
			reads := g.readEnqueue(nil, watchCounter, 1, "n")
			reads = g.readEnqueue(reads, 0xF50100, 0x36, "wram")
			reads = g.enqueueMainRead(reads)
			g.priorityReadsMu.Lock()
			g.priorityReads = [3][]snes.Read{2: reads}
			g.readsForWatch = true
			if g.cycleReads == nil {
				g.cycleReads = g.readEnqueue(nil, 0xF5F000, 0xFE, "c")
				g.cycleReads = g.readEnqueue(g.cycleReads, 0xF5F280, 0xC0, "c")
			}
			g.priorityReadsMu.Unlock()
		}
		request()

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			g.watchReads(ctx, q)
		}()
		defer func() {
			cancel()
			<-done
		}()

		// the first batches go out the ordinary way while the unions grow to the reads; count from the 60th:
		const warmUp, want = 60, 600
		var seen, batches, cycleBatches, wrongCycle, gaps int
		var missesAtStart uint64
		var last uint8
		var start time.Time
		for batches < want {
			var rsps []snes.Response
			select {
			case rsps = <-g.readComplete:
			case <-time.After(5 * time.Second):
				t.Fatalf("after %d batches: none for 5 s", seen)
			}
			request()
			seen++
			var n uint8
			cycle := 0
			for _, rsp := range rsps {
				switch rsp.Extra {
				case "n":
					n = rsp.Data[0]
				case "c":
					cycle++
				}
			}
			if seen <= warmUp {
				last = n
				start = time.Now()
				missesAtStart = g.watch.misses.Load()
				continue
			}
			if n != last+1 {
				gaps += int(n - last - 1)
			}
			last = n
			batches++
			if cycle > 0 {
				cycleBatches++
				if cycle != 2 || n&7 != cyclePhase {
					wrongCycle++
				}
			} else if n&7 == cyclePhase {
				wrongCycle++
			}
		}
		el := time.Since(start)
		w := &g.watch
		t.Logf("%d batches in %v (%.1f/s), %d with the SRAM cycle; %d frames missed; watch: %d events, %d skipped, %d idle, %d misses, %d cycle events late",
			batches, el, float64(batches)/el.Seconds(), cycleBatches, gaps, w.events.Load(), w.skipped.Load(), w.idle.Load(), w.misses.Load(), w.unpaired.Load())
		if gaps > 0 || wrongCycle > 0 {
			t.Errorf("%d frames missed, %d batches with the SRAM cycle on the wrong frames", gaps, wrongCycle)
		}
		if float64(batches)/el.Seconds() < 55 {
			t.Errorf("%.1f batches/s", float64(batches)/el.Seconds())
		}
		if m := w.misses.Load() - missesAtStart; m > 0 {
			t.Errorf("%d misses after the warm-up", m)
		}
	})
}
