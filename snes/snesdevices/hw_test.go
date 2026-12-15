package snesdevices

// Tests of the queue's watch and SRAM control against a real FX Pak Pro on USB
// running ALTTP: skipped unless O2_FXPAK_HW is set. Nothing on the card or in
// memory is changed, except that SRAM is written to its save file once.

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"o2/snes"
)

func openHW(t *testing.T) snes.Queue {
	t.Helper()
	if os.Getenv("O2_FXPAK_HW") == "" {
		t.Skip("O2_FXPAK_HW is not set")
	}
	initDrivers()
	d, ok := snes.DriverByName("fxpakpro")
	if !ok {
		t.Fatal("no fxpakpro driver")
	}
	descs, err := d.Detect()
	if err != nil {
		t.Fatal(err)
	}
	if len(descs) == 0 {
		t.Fatal("no FX Pak Pro found")
	}
	q, err := d.Open(descs[0])
	if err != nil {
		t.Fatal(err)
	}
	return q
}

// TestHW_WatchReads watches ALTTP's frame counter ($7E001A, which the NMI handler increments on every non-lag frame;
// it runs on an unpatched ROM, unlike games/alttp/watch.go's watches on the patch's counter) with a 6 KiB union of
// reads, and checks that every event is the next value of that counter.
func TestHW_WatchReads(t *testing.T) {
	q := openHW(t)
	defer q.Close()
	rw := q.(snes.ReadWatcher)
	if !rw.CanWatchReads() {
		t.Fatal("the FX Pak Pro should watch memory")
	}
	regions, budget := q.(snes.WatchLimiter).WatchLimits()
	t.Logf("watch limits: %d regions, %d bytes per frame", regions, budget)
	if regions != 256 || budget == 0 {
		t.FailNow()
	}

	reads := []snes.Read{{Address: 0xF5001A, Size: 1, Extra: "frame"}, {Address: 0xE00000, Size: 0xF0, Extra: "sram"}}
	n := uint32(23)
	if v := os.Getenv("O2_FXPAK_HW_REGIONS"); v != "" {
		x, _ := strconv.Atoi(v)
		n = uint32(x)
	}
	for i := uint32(0); i < n; i++ {
		reads = append(reads, snes.Read{Address: 0xF50100 + i*0xF0, Size: 0xF0})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	errEnough := errors.New("enough")
	const want = 300
	var events, missed int
	var skippedTotal uint32
	var last byte
	start := time.Now()
	err := rw.WatchReads(ctx, 0xF5001A, 0, 0, reads, func(_ uint8, rsps []snes.Response, skipped uint32) error {
		if len(rsps) != len(reads) || rsps[0].Extra != "frame" || rsps[1].Extra != "sram" || len(rsps[1].Data) != 0xF0 {
			t.Fatalf("unexpected responses: %d", len(rsps))
		}
		frame := rsps[0].Data[0]
		if events > 0 && frame != last+1 {
			missed += int(frame - last - 1)
		}
		if events > 0 {
			skippedTotal += skipped
		}
		last = frame
		events++
		if events == want {
			return errEnough
		}
		return nil
	})
	if !errors.Is(err, errEnough) {
		t.Fatalf("WatchReads: %v", err)
	}
	el := time.Since(start)
	t.Logf("%d events of %d bytes in %v (%.1f/s), %d frames missed", events, 0xF0*(n+1)+1, el, float64(events)/el.Seconds(), missed)
	if missed > 0 {
		t.Errorf("%d frames missed", missed)
	}
}

// TestHW_SRAMAutoSave turns auto-save off, syncs SRAM, and closes the queue, which turns auto-save back to the
// card's configuration.
func TestHW_SRAMAutoSave(t *testing.T) {
	q := openHW(t)
	saver := q.(snes.SRAMSaver)
	if err := saver.DisableSRAMAutoSave(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := saver.SyncSRAM(); err != nil {
		t.Fatal(err)
	}
	t.Logf("SyncSRAM %v", time.Since(start))
	if err := q.Close(); err != nil {
		t.Fatal(err)
	}
}
