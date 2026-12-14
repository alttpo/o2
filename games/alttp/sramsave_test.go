package alttp

import (
	"context"
	"io"
	"sync/atomic"
	"testing"
	"time"
)

func TestSRAMSyncReason(t *testing.T) {
	for _, tc := range []struct {
		lastModule, lastSub, module, sub int
		sync                             bool
	}{
		{0x07, 0x00, 0x0E, 0x01, true},  // opening the pause menu
		{0x0E, 0x01, 0x0E, 0x01, false}, // still in it
		{0x0E, 0x01, 0x07, 0x00, false}, // closing it
		{0x0E, 0x0B, 0x17, 0x00, false}, // save and quit chosen; not saved yet
		{0x17, 0x01, 0x12, 0x09, true},  // save and quit goes on through the game over's save
		{0x12, 0x09, 0x07, 0x00, true},  // save and continue
		{0x12, 0x09, 0x01, 0x00, true},  // save and quit to the file select
		{0x12, 0x03, 0x12, 0x09, false}, // within the game over
		{0x07, 0x00, 0x09, 0x00, false},
	} {
		got := sramSyncReason(tc.lastModule, tc.lastSub, tc.module, tc.sub) != ""
		if got != tc.sync {
			t.Errorf("[$%02x,$%02x] -> [$%02x,$%02x]: sync %v; expected %v", tc.lastModule, tc.lastSub, tc.module, tc.sub, got, tc.sync)
		}
	}
}

// saverWatchQueue is a watchQueue whose device lets o2 turn auto-save off and sync SRAM.
type saverWatchQueue struct {
	watchQueue
	disabled atomic.Int32
	syncs    atomic.Int32
}

func (q *saverWatchQueue) DisableSRAMAutoSave() error { q.disabled.Add(1); return nil }
func (q *saverWatchQueue) SyncSRAM() error            { q.syncs.Add(1); return nil }

func TestSRAMSave_WatchTurnsAutoSaveOffAndSyncs(t *testing.T) {
	gs, err := createTestGameSync("VT test", "o2player", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	g := gs.g
	g.running.Store(true)
	q := &saverWatchQueue{watchQueue: watchQueue{testQueue: testQueue{E: gs.e}, tick: make(chan struct{})}}
	g.queue = q

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.watchReads(ctx, q)
	}()

	waitFor := func(what string, cond func() bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}
	waitFor("auto-save off", func() bool { return q.disabled.Load() == 1 })

	g.noteModuleForSRAM(0x07, 0x00, 0x0E, 0x01)
	waitFor("a sync in the pause menu", func() bool { return q.syncs.Load() == 1 })
	g.noteModuleForSRAM(0x07, 0x00, 0x09, 0x00)
	g.noteModuleForSRAM(0x12, 0x09, 0x07, 0x00)
	waitFor("a sync after the save menu", func() bool { return q.syncs.Load() == 2 })

	cancel()
	<-done
	// the watch is done with the queue, so o2 doesn't sync through it any more:
	g.noteModuleForSRAM(0x07, 0x00, 0x0E, 0x01)
	time.Sleep(20 * time.Millisecond)
	if n := q.syncs.Load(); n != 2 {
		t.Errorf("expected no sync once the watch stopped; got %d syncs", n)
	}
}
