package alttp

import (
	"sync"
	"sync/atomic"
	"time"

	"o2/snes"
)

// SRAM saves on devices that write the game's SRAM to its save file by themselves (snes.SRAMSaver: an FX Pak Pro
// with the USB protocol extensions, or an emulator of one).
//
// Such a device notices SRAM changes by checksumming all of the cart's SRAM in its main loop, every quarter second
// or so, and o2's patch makes ALTTP's SRAM 32 KiB and o2 writes into it every frame: each checksum keeps the device
// from its memory watch for about 60 msec (3-4 frames missed), and it saves the file over and over. So o2 turns
// auto-save off while it runs the game (the queue turns it back on when it closes), and has the device write the
// save file when the game has saved, after the save menus (the game over's save and continue or save and quit, or
// save and quit from the pause menu: all leave module $12 or $17 once the game wrote the save file), and when the
// player opens the pause menu ($0E $01), where a stall goes unnoticed.

// sramSave is the game's SRAM save state.
type sramSave struct {
	mu    sync.Mutex
	saver snes.SRAMSaver // nil unless auto-save is off on the device

	syncing atomic.Bool
}

// disableSRAMAutoSave turns q's device's auto-save off, if it has one; the device then saves only when syncSRAM asks.
func (g *Game) disableSRAMAutoSave(q snes.Queue) {
	saver, ok := q.(snes.SRAMSaver)
	if !ok {
		return
	}
	if err := saver.DisableSRAMAutoSave(); err != nil {
		g.log.Printf("alttp: sram: could not turn the device's auto-save off: %v\n", err)
		return
	}
	g.sramSave.mu.Lock()
	g.sramSave.saver = saver
	g.sramSave.mu.Unlock()
	g.log.Printf("alttp: sram: the device's auto-save is off; o2 saves after the save menus and in the pause menu\n")
}

// forgetSRAMSaver drops q's saver once o2 stops using q.
func (g *Game) forgetSRAMSaver(q snes.Queue) {
	saver, _ := q.(snes.SRAMSaver)
	g.sramSave.mu.Lock()
	if saver != nil && g.sramSave.saver == saver {
		g.sramSave.saver = nil
	}
	g.sramSave.mu.Unlock()
}

// sramSyncReason tells whether the module change from (lastModule, lastSub) to (module, sub) calls for writing the
// save file, and why.
func sramSyncReason(lastModule, lastSub, module, sub int) string {
	if (lastModule == 0x12 || lastModule == 0x17) && module != lastModule {
		return "after the save menu"
	}
	if module == 0x0E && sub == 0x01 && !(lastModule == 0x0E && lastSub == 0x01) {
		return "in the pause menu"
	}
	return ""
}

// noteModuleForSRAM has the device write the save file when the module change calls for it.
func (g *Game) noteModuleForSRAM(lastModule, lastSub, module, sub int) {
	if reason := sramSyncReason(lastModule, lastSub, module, sub); reason != "" {
		g.syncSRAM(reason)
	}
}

// syncSRAM has the device write the save file, without waiting for it; a sync already running is enough.
func (g *Game) syncSRAM(reason string) {
	g.sramSave.mu.Lock()
	saver := g.sramSave.saver
	g.sramSave.mu.Unlock()
	if saver == nil || !g.sramSave.syncing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer g.sramSave.syncing.Store(false)
		start := time.Now()
		if err := saver.SyncSRAM(); err != nil {
			g.log.Printf("alttp: sram: could not write the save file %s: %v\n", reason, err)
			return
		}
		g.log.Printf("alttp: sram: wrote the save file %s (%d msec)\n", reason, time.Since(start).Milliseconds())
	}()
}
