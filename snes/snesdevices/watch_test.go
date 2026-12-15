package snesdevices

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/alttpo/snes-devices/drivers/fxpakpro/fxpaksim"

	"o2/snes"
)

// initOnce initializes the drivers once for the tests that need the real ones (they register globally).
var initOnce sync.Once

func initDrivers() { initOnce.Do(Init) }

func TestQueue_NoWatchWithoutSupport(t *testing.T) {
	_, q := openFake(t)
	rw, ok := q.(snes.ReadWatcher)
	if !ok {
		t.Fatal("queue should implement snes.ReadWatcher")
	}
	if rw.CanWatchReads() {
		t.Fatal("a device without watches can't watch")
	}
}

// TestQueue_WatchReads watches memory on a simulated FX Pak Pro over TCP (no hardware) with ALTTP's NMI handshake:
// the "NMI" sets the counter to 1, the "main loop" writes the frame's data and clears it; the watch must fire once per
// frame, after the data is written.
func TestQueue_WatchReads(t *testing.T) {
	initDrivers()

	sim, err := fxpaksim.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer sim.Close()
	// Frame counts frames in a byte of its own; the handshake below sets the watched byte itself:
	sim.SetCounter(0xF5FFFF)

	d, ok := snes.DriverByName("fxpaktcp")
	if !ok {
		t.Fatal("no fxpaktcp driver")
	}
	q, err := d.Open(&DeviceDescriptor{Uri: "fxpaktcp://" + sim.Addr()})
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()

	rw, ok := q.(snes.ReadWatcher)
	if !ok || !rw.CanWatchReads() {
		t.Fatal("the simulated device should watch memory")
	}
	if regions, budget := q.(snes.WatchLimiter).WatchLimits(); regions != 256 || budget == 0 {
		t.Fatalf("watch limits: %d regions, %d bytes per frame", regions, budget)
	}

	// a frame counter in SRAM, as the ALTTP patch keeps one (games/alttp/watch.go):
	const counter = 0xE0700E
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// frames: the data first, then the counter:
	go func() {
		for frame := byte(1); ctx.Err() == nil; frame++ {
			sim.Frame(func(mem []byte) {
				mem[0xF50100], mem[0xF50101], mem[0xF50102] = frame, frame, frame
				mem[0xE00010] = ^frame
				mem[counter] = frame
			})
			time.Sleep(5 * time.Millisecond)
		}
	}()

	// two watches at once on the counter: one every frame, one every 8th frame (at phase 7):
	errEnough := errors.New("enough")
	type result struct {
		events int
		err    error
	}
	results := make(chan result, 2)
	watch := func(bits, phase uint8, reads []snes.Read, check func(value uint8, rsps []snes.Response) error) {
		var r result
		r.err = rw.WatchReads(ctx, counter, bits, phase, reads, func(value uint8, rsps []snes.Response, skipped uint32) error {
			if len(rsps) != len(reads) {
				return fmt.Errorf("expected %d responses; got %d", len(reads), len(rsps))
			}
			for i := range rsps {
				if rsps[i].Address != reads[i].Address || rsps[i].Extra != reads[i].Extra || len(rsps[i].Data) != int(reads[i].Size) {
					return fmt.Errorf("unexpected response %d: %+v", i, rsps[i])
				}
			}
			if value&(1<<bits-1) != phase {
				return fmt.Errorf("counter $%02x does not match phase %d of %d bits", value, phase, bits)
			}
			if err := check(value, rsps); err != nil {
				return err
			}
			r.events++
			if r.events == 5 {
				return errEnough
			}
			return nil
		})
		results <- r
	}
	var last byte
	go watch(0, 0, []snes.Read{{Address: 0xF50100, Size: 3, Extra: "wram"}}, func(value uint8, rsps []snes.Response) error {
		w := rsps[0].Data
		if w[0] != value || w[1] != value || w[2] != value {
			return fmt.Errorf("frame $%02x: data of another frame: % x", value, w)
		}
		if last != 0 && value == last {
			return fmt.Errorf("frame $%02x delivered twice", value)
		}
		last = value
		return nil
	})
	go watch(3, 7, []snes.Read{{Address: 0xE00010, Size: 1, Extra: "sram"}}, func(value uint8, rsps []snes.Response) error {
		if rsps[0].Data[0] != ^value {
			return fmt.Errorf("frame $%02x: data of another frame: % x", value, rsps[0].Data)
		}
		return nil
	})
	for i := 0; i < 2; i++ {
		if r := <-results; !errors.Is(r.err, errEnough) {
			t.Errorf("WatchReads: %d events, then %v", r.events, r.err)
		}
	}
}

// TestQueue_SRAMAutoSave turns a simulated FX Pak Pro's auto-save off, syncs SRAM, and checks that closing the
// queue turns auto-save back to the device's configuration.
func TestQueue_SRAMAutoSave(t *testing.T) {
	initDrivers()

	sim, err := fxpaksim.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer sim.Close()
	sim.SetSRAM(true)

	d, _ := snes.DriverByName("fxpaktcp")
	q, err := d.Open(&DeviceDescriptor{Uri: "fxpaktcp://" + sim.Addr()})
	if err != nil {
		t.Fatal(err)
	}

	saver, ok := q.(snes.SRAMSaver)
	if !ok {
		t.Fatal("queue should implement snes.SRAMSaver")
	}
	if err = saver.DisableSRAMAutoSave(); err != nil {
		t.Fatal(err)
	}
	if err = saver.SyncSRAM(); err != nil {
		t.Fatal(err)
	}
	if err = q.Close(); err != nil {
		t.Fatal(err)
	}

	const opSRAM = 0x14
	st := sim.Stats()
	if st.Commands[opSRAM] != 3 {
		t.Errorf("expected 3 SRAM commands (auto-save off, sync, back to the configuration); got %d", st.Commands[opSRAM])
	}
	if st.SRAMSyncs != 1 {
		t.Errorf("expected 1 SRAM sync; got %d", st.SRAMSyncs)
	}
	if sim.AutoSave()&2 != 0 {
		t.Errorf("auto-save still overridden: state %#x", sim.AutoSave())
	}
}

func TestQueue_SRAMAutoSaveUnsupported(t *testing.T) {
	_, q := openFake(t)
	if err := q.(snes.SRAMSaver).DisableSRAMAutoSave(); err == nil {
		t.Fatal("a device without SRAM control can't turn auto-save off")
	}
}
