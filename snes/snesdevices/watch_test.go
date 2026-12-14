package snesdevices

import (
	"context"
	"errors"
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

	const counter = 0xF50012
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// frames:
	go func() {
		for frame := byte(1); ctx.Err() == nil; frame++ {
			sim.Frame(func(mem []byte) { mem[counter] = 1 })
			time.Sleep(2 * time.Millisecond)
			sim.Frame(func(mem []byte) {
				mem[0xF50100], mem[0xF50101], mem[0xF50102] = frame, frame, frame
				mem[0xE00010] = ^frame
				mem[counter] = 0
			})
			time.Sleep(3 * time.Millisecond)
		}
	}()

	reads := []snes.Read{
		{Address: 0xF50100, Size: 3, Extra: "wram"},
		{Address: 0xE00010, Size: 1, Extra: "sram"},
	}
	errEnough := errors.New("enough")
	var events int
	var last byte
	err = rw.WatchReads(ctx, counter, 1, 0, reads, func(rsps []snes.Response, skipped uint32) error {
		if len(rsps) != 2 {
			t.Fatalf("expected 2 responses; got %d", len(rsps))
		}
		w, s := rsps[0], rsps[1]
		if w.Address != 0xF50100 || w.Size != 3 || w.Extra != "wram" || len(w.Data) != 3 || s.Extra != "sram" {
			t.Fatalf("unexpected responses: %+v", rsps)
		}
		frame := w.Data[0]
		if w.Data[1] != frame || w.Data[2] != frame || s.Data[0] != ^frame {
			t.Fatalf("data of different frames: % x, % x", w.Data, s.Data)
		}
		// skipped is meaningless here: the device counts the matching values the byte passed over as if it were
		// a counter, so 0 -> 1 -> 0 reads as a wrap past 127 other even values:
		if events > 0 && frame == last {
			t.Errorf("frame %d delivered twice", frame)
		}
		last = frame
		events++
		if events == 20 {
			return errEnough
		}
		return nil
	})
	if !errors.Is(err, errEnough) {
		t.Fatalf("WatchReads: %v", err)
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
