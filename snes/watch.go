package snes

import "context"

// ReadWatcher is implemented by queues whose device can read memory by itself every time the SNES finishes a frame
// (an FX Pak Pro, or an emulator, that speaks Remex). The data arrives once per frame, without polling, so it is never
// read twice in the same frame nor misses one, unless the host falls behind.
type ReadWatcher interface {
	// CanWatchReads reports whether the device supports WatchReads. The first call may talk to the device; the
	// answer is then remembered for the queue.
	CanWatchReads() bool

	// WatchReads reads reads every time the byte at counter (an FX Pak Pro address) changes to a value whose low
	// counterBits bits equal counterPhase (with counterBits 0: on every change), and calls deliver with the
	// responses, in request order, and with how many such changes were missed since the previous call. It runs until
	// ctx ends (returning nil), deliver fails (returning its error), or the device fails. The responses' Completion
	// callbacks are not called.
	WatchReads(ctx context.Context, counter uint32, counterBits, counterPhase uint8, reads []Read, deliver func(rsps []Response, skipped uint32) error) error
}

// SRAMSaver is implemented by queues whose device writes the game's SRAM to its save file by itself (auto-save) and
// lets the host turn that off and write it when it chooses (Remex).
type SRAMSaver interface {
	// DisableSRAMAutoSave turns the device's auto-save off until the queue closes, which turns it back to the
	// device's configuration.
	DisableSRAMAutoSave() error

	// SyncSRAM writes the game's SRAM to its save file now.
	SyncSRAM() error
}
