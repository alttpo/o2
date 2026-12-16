package alttp

import (
	"os"
	"testing"
	"time"

	"o2/snes"
)

// TestHW_stock runs o2's device paths against a real FX Pak Pro with stock firmware, without the USB protocol
// extensions (upstream v1.11.2 or v1.12.0): skipped unless O2_FXPAK_HW and O2_FXPAK_HW_STOCK are set. It uploads and
// boots the patched ROM with legacy commands, checks that watches and SRAM control are reported missing (so o2 polls
// and leaves auto-save alone), and polls the patch's frame done counter as o2 does without watches.
func TestHW_stock(t *testing.T) {
	if os.Getenv("O2_FXPAK_HW_STOCK") == "" {
		t.Skip("O2_FXPAK_HW_STOCK is not set")
	}
	q := openHWQueue(t)

	rw, ok := q.(snes.ReadWatcher)
	if !ok {
		t.Fatalf("%T is not a ReadWatcher", q)
	}
	if rw.CanWatchReads() {
		t.Fatal("stock firmware should not watch memory")
	}
	if regions, budget := q.(snes.WatchLimiter).WatchLimits(); regions != 0 || budget != 0 {
		t.Fatalf("watch limits %d %d", regions, budget)
	}
	if saver, ok := q.(snes.SRAMSaver); ok {
		if err := saver.DisableSRAMAutoSave(); err == nil {
			t.Fatal("DisableSRAMAutoSave succeeded on stock firmware")
		} else {
			t.Logf("DisableSRAMAutoSave: %v", err)
		}
		if err := saver.SyncSRAM(); err == nil {
			t.Fatal("SyncSRAM succeeded on stock firmware")
		}
	}

	bootPatchedROM(t, q)

	// poll as o2 does without watches: one read of the counter plus a 2 KiB WRAM union every 8 ms
	var seen, steps, gaps int
	var maxRTT time.Duration
	last := hwRead(t, q, watchCounter, 1)[0]
	start := time.Now()
	for time.Since(start) < 5*time.Second {
		t0 := time.Now()
		c := hwRead(t, q, watchCounter, 1)[0]
		if w := hwRead(t, q, 0xF50000, 0x800); len(w) != 0x800 {
			t.Fatalf("WRAM read %d bytes", len(w))
		}
		if rtt := time.Since(t0); rtt > maxRTT {
			maxRTT = rtt
		}
		seen++
		if d := c - last; d > 0 {
			steps += int(d)
			if d > 1 {
				gaps++
			}
		}
		last = c
		time.Sleep(8 * time.Millisecond)
	}
	el := time.Since(start)
	t.Logf("%d polls in %v (%.1f/s); counter advanced %d (%.1f frames/s), %d polls saw it jump by more than 1; slowest poll %v",
		seen, el, float64(seen)/el.Seconds(), steps, float64(steps)/el.Seconds(), gaps, maxRTT)
	if steps == 0 {
		t.Fatal("the frame done counter did not run")
	}
}
