package alttp

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"github.com/alttpo/snes/asm"
	"github.com/alttpo/snes/mapping/lorom"
	"io"
	"log"
	"o2/snes"
	"o2/util"
	"slices"
	"strings"
)

// SRAM layout in bank $70. $706000..$707FFF is free in vanilla, which uses $700000..$701FFF, and in z3randomizer
// based ROMs, which use $700000..$705FFF (their save backup is $704000..$705FFF). z3randomizer's memory map
// (LTTP_RND_GeneralBugfixes.asm) names $70:6000 (8K) "Scratch buffers", but no code of its mainline or Door Randomizer
// trees addresses it (sram.asm's last label is SaveBackupSRAM, $704000); a randomizer that starts using it would
// clash with all of this:
//
//	$706000..$7062FF  zeroed by the patched init code on reset:
//	  $706000           capture tables: ancilla types ($40 bytes) and chrs ($100 bytes); see emitCaptureExtras
//	  $706140..$70623E  copy of Link's OAM entries and the local player's captured sparkles, dust, projectiles and
//	                    carried and thrown objects, sound effects and follower, written by the trampoline every frame
//	  $7062F0..$7062F3  the player's colors for Link's palette (written by o2); see linkcolor.go
//	  $7062F4..$7062FC  remote sound effects for the game to play (written by o2); see sfx.go
//	$706300..$706605  remote map16 changes staged for area loads (written by o2; both tables are emptied by the
//	                  init code); see map16stage.go
//	$706610..$706A15  remote manipulable objects staged for room loads (written by o2), and
//	$706A20..$706A67  the pending list and scratch of the room load hook; see manipstage.go
//	$706A70..$706AB9  enemies drawing their death this frame and scratch of the capture routine; see remotesprites.go
//	$706AC0..$706BBE  remote sprites table (written by o2; zeroed by the init code); see remotesprites.go
//	$706BC0..$706C4D  remote sprites state (written by the game code; zeroed by the init code)
//	$706C50..$706D1B  remoteFrame's recording of the last frame drawn, for a late frame to replay, and its counters of
//	                  late frames; see remoteReplayAddr
//	$706D20..$706D63  the rupees of rupee floors deleted in the room (emptied by the init code); see syncrupees.go
//	$707000..$70700F  run timing and gates; see runtiming.go
//	$7070F0..$7070F7  scratch of the ROM routines that generated update routines call; see updatedata.go
//	$707100..$70727F  update data buffer A: tables for the ROM routines called by the routine in buffer A
//	$707280..$7073FF  update data buffer B: the same for buffer B
//	$707400..$7077FF  update routine buffer A
//	$707800..$707BFF  update routine buffer B
//	$707C00..$707C14  SRAM stub, copied from ROM by the patched init code; see emitSRAMStub:
//	  $707C00           update stub: RTS, which callUpdate's JSR points at after a reset
//	  $707C01           callUpdate: `JSR` to the update routine o2 wrote last, called by preMain
//	  $707C05           `JML map16Update`, called by generated map16 update routines
//	  $707C09           `JML manipUpdate`, called by generated manipulable object update routines
//	  $707C0D           `JML openChests`, called by generated room state update routines
//	  $707C11           `JML flyingTilesErase`, called by generated flying tiles update routines
//	  $707C15           `JML killDeadEnemies`, called by generated enemies killed update routines
//	$707FF0..$707FFF  patch signature, copied from ROM by the patched init code; see signature.go
const (
	// SRAM buffers that generated update routines are written to, alternately. callUpdate's JSR is only pointed
	// at one of these buffers after a routine was written there:
	updateBufAAddr = uint32(0x707400)
	updateBufBAddr = uint32(0x707800)
	// updateBufSize is the size of each buffer and the maximum size of a generated update routine. Routines larger
	// than 255 bytes are written in several chunks; callUpdate's JSR is only redirected after all of them:
	updateBufSize = 0x400

	// the SRAM stub: the only code in SRAM, since o2 rewrites part of it at runtime. The rest of the patch's code runs
	// from ROM (see patchROM), at addresses that depend on the ROM; the stub's JMLs let o2's generated update routines
	// call the ROM routines without knowing where they are:
	sramStubAddr = uint32(0x707C00)
	sramStubEnd  = uint32(0x707C19)
	// updateStubAddr is an RTS that callUpdate's JSR points at after a reset, until the first update routine is
	// written. o2 only rewrites the high byte of the JSR's operand (a single byte write cannot be torn), so the low
	// byte must be the same as the update buffers':
	updateStubAddr = sramStubAddr
	// callUpdateAddr is `JSR updateStubAddr; RTL`, which preMain calls with JSL to run the update routine:
	callUpdateAddr = uint32(0x707C01)
	// updateJSRAddr is the high byte of callUpdate's JSR operand, which o2 points at the update routine it wrote:
	updateJSRAddr = callUpdateAddr + 2
	// the JMLs to the ROM routines that generated update routines call with JSL, with A = the address of their table
	// in the update data buffer (see updatedata.go):
	map16UpdateStubAddr = uint32(0x707C05)
	manipUpdateStubAddr = uint32(0x707C09)
	openChestsStubAddr  = uint32(0x707C0D)
	flyingTilesStubAddr = uint32(0x707C11)
	killEnemiesStubAddr = uint32(0x707C15)

	// linkOAMCopyAddr is where the trampoline copies Link's OAM entries to every frame, after the module drew them
	// and before the next frame's ClearOAMBuffer sets all their Y coordinates to $F0. See linkOAMCopy* for the layout:
	linkOAMCopyAddr = uint32(0x706140)

	// sramZeroAddr..sramZeroEnd is zeroed by the patched init code on reset:
	sramZeroAddr = uint32(0x706000)
	sramZeroEnd  = uint32(0x706300)

	// the ROM area that versions of o2 before the free ROM tables (see freerom.go) patched their init code into:
	legacyPatchStart = uint32(0x1BB1D7)
	legacyPatchEnd   = uint32(0x1BB800)
)

// layout of the copy of Link's OAM entries at linkOAMCopyAddr:
const (
	// $0352: byte offset of Link's first OAM entry in the OAM buffer at $0800:
	linkOAMCopyStart = 0
	// linkOAMCount entries copied from $0800+[$0352]: x, y, chr, attributes:
	linkOAMCopyEntries = linkOAMCopyStart + 2
	// linkOAMCount extended attributes copied from $0A20+[$0352]/4: size, x bit 8:
	linkOAMCopyExt = linkOAMCopyEntries + linkOAMCount*4
	// $0100..$0109: Link's pose as the module left it (link_dma_graphics_index, link_dma_var1..5), which o2 computes the
	// DMA source addresses of the copied entries' tiles from (see linkdma.go); those in WRAM ($0AC0..$0AD7) are still
	// the previous frame's here:
	linkOAMCopyPose     = linkOAMCopyExt + linkOAMCount
	linkOAMCopyPoseWRAM = 0x0100
	linkOAMCopyPoseSize = 0x010A - linkOAMCopyPoseWRAM
	linkOAMCopySize     = linkOAMCopyPose + linkOAMCopyPoseSize
	// captured OAM entries (see emitCaptureExtras): byte length (u16), then up to linkOAMExtrasMax entries of x, y,
	// chr, attributes, extended attributes (size << 1 | x bit 8), OAM index, and a spare byte:
	linkOAMCopyExtras    = linkOAMCopySize
	linkOAMExtrasMax     = 16
	linkOAMExtraSize     = 6
	linkOAMCopyExtrasEnd = linkOAMCopyExtras + 2 + linkOAMExtrasMax*linkOAMExtraSize + 1
	// the scroll offsets the copied entries were drawn with, as alttpo samples them: BG2 scroll minus the shake
	// offsets, x ($E2 - $011A) then y ($E8 - $011C). o2 sends these as its XOffs/YOffs so that receivers place the
	// sprites with the offsets of the same frame; offsets sampled from another frame shift the sprites by however far
	// the screen scrolled in between, e.g. during room transitions:
	linkOAMCopyScroll = linkOAMCopyExtrasEnd
	// BG1's scroll minus the shake ($E0 - $011A, $E6 - $011C) and BG3's ($E4, $EA), captured at the same time as the
	// BG2 scroll above. The game sets BG1's scroll several times a frame (the camera sets it to BG2's, then
	// OrientLampLightCone moves it to the lamp's cone), so o2 can't read it from WRAM some time after the frame:
	// it would sometimes see the camera's value, which draws the cone centered, facing down:
	linkOAMCopyBGScroll = linkOAMCopyScroll + 4
	// the local sound effects the trampoline captured, and its count of remote sound effects played (see sfx.go):
	linkOAMCopySfx = linkOAMCopyBGScroll + 8
	// the screen positions of the enemies drawing their death in the frame the extras were captured in, listed on the
	// first captured chr of enemyDeathChrs (see emitDyingEnemiesList), for o2 to leave out the death chrs near them:
	// byte length (u16; $FFFF if more than linkOAMDyingMax enemies were dying), then x and y (s16 each):
	linkOAMCopyDying = linkOAMCopySfx + sfxLocalSize
	linkOAMDyingMax  = 8
	// the follower's sprites (see emitFollowerCopy), at the offsets lfc*:
	linkOAMCopyFollower = linkOAMCopyDying + 2 + linkOAMDyingMax*4
	linkOAMCopyReadSize = linkOAMCopyFollower + lfcSize
)

// layout of the follower's sprites at linkOAMCopyFollower:
const (
	// the follower ($7EF3CC), 0 if none was found drawn this frame:
	lfcFollower = 0
	// the OAM index of its chr $22 entry:
	lfcIndex = 1
	// the entry before it (x, y, chr, attributes; Y = $F0 if it isn't the follower's chr $20, as for the purple chest
	// and the super bomb), then the chr $22 entry:
	lfcEntries = 2
	// the extended attributes of both entries (size << 1 | x bit 8):
	lfcExt = lfcEntries + 8
	// dma_var6 and dma_var7 ($0AE8, $0AEA), which the follower's chrs $20 and $22 are uploaded from:
	lfcDMA  = lfcExt + 2
	lfcSize = lfcDMA + 2
)

// o2 reads the copy with a single read of at most 255 bytes:
const _ = 255 - linkOAMCopyReadSize

type Patcher struct {
	rom *snes.ROM
	r   io.Reader
	w   io.Writer
}

func NewPatcher(rom *snes.ROM) *Patcher {
	return &Patcher{rom: rom}
}

// Patch patches the ROM for O2 support.
//
// NOTE: increment patchFormat (signature.go) for any change to the init code or frame hook emitted here; changes to
// the code copied to SRAM (emitSRAMCode) and to the SRAM layout constants change the patch version automatically.
func (p *Patcher) Patch() (err error) {
	// identify the ROM before it is modified:
	signature := makePatchSignature(p.rom.Contents)

	if _, patched := readPatchSignature(p.rom); patched {
		return fmt.Errorf("ROM is already patched by o2; select the original ROM")
	}
	if !isROMSpanFree(p.rom, patchSignatureSpan) {
		return fmt.Errorf("ROM at $%06x, where o2 writes its patch signature, is in use", patchSignatureSpan.start)
	}
	// the routines go in an empty bank in the second MiB of the ROM (see freerom.go):
	if err = expandROM(p.rom); err != nil {
		return
	}
	var patchRegion romSpan
	if patchRegion, err = findPatchRegion(p.rom); err != nil {
		return
	}
	log.Printf("alttp: patch: o2's routines go in bank $%02X\n", patchRegion.start>>16)

	// patch header to expand SRAM size:
	hdr := &p.rom.Header
	// the patch region is in the second MiB, which a header with a smaller ROM size (alttp-allhallows-eve says 1 MiB in
	// a 2 MiB ROM) may make a device mirror the first MiB over; 1024 << $0B = 2 MiB:
	if hdr.ROMSize < 0x0B {
		hdr.ROMSize = 0x0B
	}
	if hdr.RAMSize < 5 {
		// 1024 << 5 = 32768 bytes, aka $70:0000-7FFF
		hdr.RAMSize = 5
	}
	if err = p.rom.WriteHeader(); err != nil {
		return
	}

	// read from $00:802F which is where NMI should be enabled in the reset routine:
	p.readAt(0x00802F)
	var code802F []byte
	code802F, err = p.read(5)
	if err != nil {
		return
	}

	// this is what code at 802F should look like in vanilla ROMs:
	expected802F := []byte{
		// CODE_00802F:	A9 81       LDA #$81   ;\ Enable NMI, Auto-Joypad read enable.
		// CODE_008031:	8D 00 42    STA $4200  ;/
		0xA9, 0x81,
		0x8D, 0x00, 0x42,
	}

	if !bytes.Equal(code802F, expected802F) {
		// let's at least check that it's a JSL/JML followed by a NOP:
		// JSL = 0x22, JML = 0x5c
		if (code802F[0] != 0x22 && code802F[0] != 0x5c) || code802F[4] != 0xEA {
			// it's not vanilla code nor is it a JSL/JML + NOP combo:
			return fmt.Errorf("unexpected code at $00:802F: %s", hex.Dump(code802F))
		}
		// our init code appends the code it was patched over, so patching a ROM that o2 already patched would make it
		// call itself:
		target := uint32(code802F[1]) | uint32(code802F[2])<<8 | uint32(code802F[3])<<16
		if isLegacyFreeROM(target) || (target >= legacyPatchStart && target < legacyPatchEnd) {
			return fmt.Errorf("ROM is already patched by o2; select the original ROM")
		}
	}

	textBuf := &strings.Builder{}
	defer func() {
		// the listing of the generated code is too long for the log, so it goes to a file next to it:
		path, werr := util.WriteLogSibling("-patch.asm", []byte(textBuf.String()))
		if werr != nil {
			log.Printf("alttp: patch: could not write the patch listing: %v\n", werr)
		} else if path != "" {
			log.Printf("alttp: patch: wrote the patch listing to '%s'\n", path)
		}
	}()

	// frame hook:
	const frameHook = 0x008056
	// 008056 is 22 B5 80 00   JSL Module_MainRouting
	p.readAt(frameHook)
	var frameJSL []byte
	frameJSL, err = p.read(4)
	if err != nil {
		return
	}
	if frameJSL[0] != 0x22 {
		return fmt.Errorf("frame hook $008056 does not contain a JSL instruction: %s", hex.Dump(frameJSL))
	}
	gameModes := frameJSL[1:]

	// the routines and tables written to the patch region, measured with placeholder addresses and then placed by
	// allocateROM:
	fns := make(map[romFunction]uint32)
	fillRomFunctions(p.rom, fns)
	r := &patchROM{
		code802F:       code802F,
		gameModes:      gameModes,
		fnDrawMap16:    fns[fnOverworldDrawMap16Persist],
		fnRoomDraw:     fns[fnRoomDraw16x16Single],
		fnBank01RTL:    fns[fnBank01RTL],
		linkGfxBankIns: linkGfxBankInstruction(p.rom),
		reveal:         owRevealROMFor(p.rom, fns),
		fnRevealPot:    fns[fnRevealPotItem],
		potHooked:      revealPotHooked(p.rom, fns[fnRevealPotItem]),
		fnEraseTile:    fns[fnUpdateTilemapWithCommonObject],
	}
	nmiCountOK, nmiCountChain := nmiCountHookSite(p.rom)
	r.nmiCountChain = nmiCountChain
	r.musicReq = musicRequestAddr(p.rom)
	if r.musicReq == 0x7E012B {
		r.musicFbs = musicFallbacksFor(p.rom)
	}
	stageAddr := fns[fnOverworldHandleOverlays]
	stageOK, stageChain := map16StageHookSite(p.rom, stageAddr)
	r.stageChain = stageChain
	if err = r.measure(); err != nil {
		return
	}
	if err = allocateROM([]romSpan{patchRegion}, r.blocks()); err != nil {
		return
	}
	// run the routines from the FastROM mirror of the patch region; the init code enables FastROM (see emitInit):
	for _, b := range r.blocks() {
		b.addr |= fastROMBank
	}
	if err = r.write(p.rom, textBuf); err != nil {
		return
	}

	// overwrite $00:802F with a JSL (or JML, see below) to our init code:
	var pcAddr uint32
	pcAddr, err = lorom.BusAddressToPak(0x00_802F)
	a := asm.NewEmitter(p.rom.Slice(pcAddr, uint32(len(expected802F))), true)
	a.SetBase(0x00802F)
	if code802F[0] == 0x5c {
		// NOTE: FastROM randomizer replaces JSL with JML to its init and then JMLs back to $8034.
		// doing a JML to our own init and appending the randomizer's copy of 802F code to our init
		// will still JML back to $808034 and everything should work as intended:
		a.JML(r.init.addr)
	} else {
		a.JSL(r.init.addr)
	}
	a.NOP()
	if err := a.Finalize(); err != nil {
		return err
	}
	a.WriteTextTo(textBuf)
	if a.Len() != len(expected802F) {
		return fmt.Errorf("assembler failed to produce exactly %d bytes to patch", len(expected802F))
	}

	// write the patch signature:
	pcAddr, err = lorom.BusAddressToPak(patchSignatureROMAddr)
	if err != nil {
		return
	}
	copy(p.rom.Slice(pcAddr, patchSignatureSize), signature[:])
	textBuf.WriteString(fmt.Sprintf("patch signature at $%06x: % x\n", patchSignatureROMAddr, signature[:]))
	p.rom.PatchVersion = patchVersionString()

	// overwrite the frame hook with a JSL to the trampoline:
	pcAddr, err = lorom.BusAddressToPak(frameHook)
	a = asm.NewEmitter(p.rom.Slice(pcAddr, 4), true)
	a.SetBase(frameHook)
	a.JSL(r.preMain.addr)
	if err := a.Finalize(); err != nil {
		return err
	}
	a.WriteTextTo(textBuf)

	// NMI hooks in NMI_DoUpdates that upload a remote player's head, body, sword and shield tiles; without them,
	// remote players are only drawn as blobs (see Game.remoteBodyOK):
	hooks := []struct {
		addr     uint32
		expected []byte
		target   uint32
	}{
		{nmiHookPatchAddr, nmiHookPatchExpected, r.nmiHookLate},
		{nmiEarlyPatchAddr, nmiEarlyPatchExpected, r.nmiHookEarly},
		{nmiFollowerPatchAddr, nmiFollowerPatchExpected, r.nmiHookFollower},
		{nmiFollowerBottomPatchAddr, nmiFollowerBottomPatchExpected, r.nmiHookFollowerBottom},
	}
	hooksOK := true
	for _, h := range hooks {
		if pcAddr, err = lorom.BusAddressToPak(h.addr); err != nil {
			return
		}
		if c := p.rom.Slice(pcAddr, uint32(len(h.expected))); !bytes.Equal(c, h.expected) {
			log.Printf("alttp: patch: unexpected code at $%06x: % x; remote players are drawn without Link's graphics\n", h.addr, c)
			hooksOK = false
		}
	}
	if hooksOK {
		for _, h := range hooks {
			pcAddr, _ = lorom.BusAddressToPak(h.addr)
			a = asm.NewEmitter(p.rom.Slice(pcAddr, uint32(len(h.expected))), true)
			a.SetBase(h.addr)
			a.JSL(h.target)
			for a.PC() < h.addr+uint32(len(h.expected)) {
				a.NOP()
			}
			if err := a.Finalize(); err != nil {
				return err
			}
			a.WriteTextTo(textBuf)
		}
	}

	// the NMI entry hook that counts NMI frames for the run timing (see runtiming.go):
	if !nmiCountOK {
		pcAddr, _ = lorom.BusAddressToPak(nmiCountHookAddr)
		log.Printf("alttp: patch: unexpected code at $%06x: % x; no NMI frame counter for the run timing\n", nmiCountHookAddr, p.rom.Slice(pcAddr, uint32(len(nmiCountHookExpected))))
	} else {
		pcAddr, _ = lorom.BusAddressToPak(nmiCountHookAddr)
		a = asm.NewEmitter(p.rom.Slice(pcAddr, uint32(len(nmiCountHookExpected))), true)
		a.SetBase(nmiCountHookAddr)
		a.JML(r.nmiCount.addr)
		if err := a.Finalize(); err != nil {
			return err
		}
		a.WriteTextTo(textBuf)
	}

	// the hook that applies staged remote map16 changes to every overworld area load; without it, they are applied
	// once the area finished loading. Randomizers already replace the same instructions with a JSL to their own
	// routine; that JSL is pointed at the hook instead, which jumps to their routine when done:
	if !stageOK {
		pcAddr, _ = lorom.BusAddressToPak(stageAddr)
		log.Printf("alttp: patch: unexpected code at $%06x: % x; remote map16 changes appear after area loads\n", stageAddr, p.rom.Slice(pcAddr, uint32(len(map16StageHookExpected))))
	} else {
		pcAddr, _ = lorom.BusAddressToPak(stageAddr)
		n := uint32(len(map16StageHookExpected))
		if stageChain != 0 {
			n = 4
		}
		a = asm.NewEmitter(p.rom.Slice(pcAddr, n), true)
		a.SetBase(stageAddr)
		a.JSL(r.map16StageHook.addr)
		if stageChain == 0 {
			a.NOP()
		}
		if err := a.Finalize(); err != nil {
			return err
		}
		a.WriteTextTo(textBuf)
	}

	// the hook that skips rebuilding the HUD's numbers and hearts while they don't change; see hud.go:
	if skipItem := hudHookSite(p.rom); skipItem == 0 {
		log.Printf("alttp: patch: no vanilla HUD update at $%06x; the HUD is rebuilt every frame\n", hudHookAddr)
	} else {
		pcAddr, _ = lorom.BusAddressToPak(hudHookAddr)
		a = asm.NewEmitter(p.rom.Slice(pcAddr, uint32(len(hudHookExpected))), true)
		a.SetBase(hudHookAddr)
		emitHUDHookSite(a, r.hudCheck.addr, skipItem)
		if err := a.Finalize(); err != nil {
			return err
		}
		a.WriteTextTo(textBuf)
	}

	// the hook that applies staged remote manipulable objects to every room load; without it, they are applied once the
	// room finished loading:
	pcAddr, _ = lorom.BusAddressToPak(manipStageHookAddr)
	if c := p.rom.Slice(pcAddr, uint32(len(manipStageHookExpected))); !bytes.Equal(c, manipStageHookExpected) {
		log.Printf("alttp: patch: unexpected code at $%06x: % x; remote pots and blocks appear after room loads\n", manipStageHookAddr, c)
	} else {
		a = asm.NewEmitter(p.rom.Slice(pcAddr, uint32(len(manipStageHookExpected))), true)
		a.SetBase(manipStageHookAddr)
		a.JSL(r.manipStageHook.addr)
		a.NOP()
		if err := a.Finalize(); err != nil {
			return err
		}
		a.WriteTextTo(textBuf)
	}

	// the hook that logs the rupees of rupee floors deleted, for the players in the same room; see syncrupees.go:
	if rupeeAddr, ok := rupeeHookSite(p.rom, fns); !ok {
		log.Printf("alttp: patch: unexpected code at DeleteRupeeTile+$%02x; rupee floors are not synced\n", rupeeHookOffset)
	} else {
		pcAddr, _ = lorom.BusAddressToPak(rupeeAddr)
		a = asm.NewEmitter(p.rom.Slice(pcAddr, 4), true)
		a.SetBase(rupeeAddr)
		a.JSL(r.rupeeHook.addr)
		if err := a.Finalize(); err != nil {
			return err
		}
		a.WriteTextTo(textBuf)
	}

	return nil
}

// emitSRAMStub emits the SRAM stub at sramStubAddr; jmls are the ROM addresses of the routines that its JMLs at
// map16UpdateStubAddr, manipUpdateStubAddr, openChestsStubAddr, flyingTilesStubAddr and killEnemiesStubAddr jump to.
func emitSRAMStub(a *asm.Emitter, map16Update, manipUpdate, openChests, flyingTiles, killEnemies uint32) {
	a.AssumeSEP(0x30)
	if a.Label("updateStub") != updateStubAddr {
		panic(fmt.Errorf("updateStubAddr expected to be $%06x but got $%06x", a.PC(), updateStubAddr))
	}
	a.RTS()
	if a.Label("callUpdate") != callUpdateAddr {
		panic(fmt.Errorf("callUpdateAddr expected to be $%06x but got $%06x", a.PC(), callUpdateAddr))
	}
	a.Comment("o2 points this JSR at the update routine it wrote last:")
	a.JSR_abs(uint16(updateStubAddr & 0xFFFF))
	a.RTL()
	for _, j := range []struct {
		name string
		addr uint32
		to   uint32
	}{
		{"map16UpdateStub", map16UpdateStubAddr, map16Update},
		{"manipUpdateStub", manipUpdateStubAddr, manipUpdate},
		{"openChestsStub", openChestsStubAddr, openChests},
		{"flyingTilesStub", flyingTilesStubAddr, flyingTiles},
		{"killEnemiesStub", killEnemiesStubAddr, killEnemies},
	} {
		if a.Label(j.name) != j.addr {
			panic(fmt.Errorf("%s expected to be $%06x but got $%06x", j.name, a.PC(), j.addr))
		}
		a.JML(j.to)
	}
	if a.PC() != sramStubEnd {
		panic(fmt.Errorf("sramStubEnd expected to be $%06x but got $%06x", a.PC(), sramStubEnd))
	}
}

// emitPreMain emits the trampoline that the frame hook calls with JSL every frame instead of `JSL Module_MainRouting`
// (gameModes is its operand). It counts the frame and latches the run's start and finish (see runtiming.go), runs the
// module, then the update routine if the module left a safe one in $10, and then, if the sprites gate is set, copies
// Link's OAM entries and the captured sprites for o2 and draws the remote players with the routine at remoteFrame.
// Everything after the module checks the time first (see lagcheck.go). Last, it counts the frame done (rtmFrameDone),
// which is what o2's memory watches fire on. Called with A and X 8-bit.
func emitPreMain(a *asm.Emitter, gameModes []byte, remoteFrame, manipPending uint32) {
	a.AssumeSEP(0x30)
	a.Label("preMain")
	emitRunTiming(a)

	// jsl to mainrouting that we patched over:
	a.JSL_lhb(gameModes[0], gameModes[1], gameModes[2])

	a.Comment("only update during safe modules (the update routine checks the time itself):")
	a.SEP(0x30)
	a.LDA_dp(0x10)
	// >= $19    : bad
	a.CMP_imm8_b(0x19)
	a.BCS("syncExit")
	// <= $06    : bad
	a.CMP_imm8_b(0x07)
	a.BCC("syncExit")
	// == $08    : bad
	a.CMP_imm8_b(0x08)
	a.BEQ("syncExit")
	// == $0A    : bad
	a.CMP_imm8_b(0x0A)
	a.BEQ("syncExit")
	// == $14    : bad
	a.CMP_imm8_b(0x14)
	a.BEQ("syncExit")
	a.JSL(callUpdateAddr)

	a.Label("syncExit")

	emitLinkColor(a)
	emitSfx(a)
	a.Comment("apply the attributes of manipulable objects the room load applied:")
	a.JSL(manipPending)
	a.Comment("the whole OAM table for the players watching, before remoteFrame draws the remote players into it:")
	a.Label("fullOAMGate")
	a.Comment("the full OAM gate (fullOAM_done is too far for a branch):")
	a.LDA_long(gatesAddr)
	a.AND_imm8_b(gateFullOAM)
	a.BNE("fullOAM_on")
	a.JMP_abs("fullOAM_done")
	a.Label("fullOAM_on")
	emitTimeCheckLong(a, mustLateLineFor(fullOAMCopyCycles, "full OAM copy"), "fullOAM_time", "fullOAM_done")
	emitFullOAMCopy(a)
	a.Label("fullOAM_done")
	a.Comment("remote sprites: copy Link's OAM entries, sparkles and dust for o2 to send, and draw remote players:")
	a.Comment("the sprites gate (preMainExit is too far for a branch):")
	a.Label("spritesGate")
	a.LDA_long(gatesAddr)
	a.AND_imm8_b(gateSprites)
	a.BNE("preMain_sprites")
	a.JMP_abs("preMainExit")
	a.Label("preMain_sprites")
	emitTimeCheckLong(a, mustLateLineFor(linkOAMCopyCycles, "Link OAM copy"), "linkOAMCopy_time", "linkOAMCopy_late")
	emitLinkOAMCopy(a)
	a.Label("linkOAMCopy_late")
	a.Comment("remoteFrame checks the time itself; started too late, it only draws or replays:")
	a.JSL(remoteFrame)
	a.Label("preMainExit")
	a.Comment("the frame's work is done: count it for o2's memory watches (see watch.go):")
	a.PHP()
	a.SEP(0x20)
	a.LDA_long(frameDoneAddr)
	a.INC()
	a.STA_long(frameDoneAddr)
	a.PLP()
	a.RTL()
}

// patchROM is the code the patcher writes to the patch region, in blocks that allocateROM places there:
type patchROM struct {
	// the code at $00:802F that the init code runs after its own:
	code802F []byte
	// the operand of the `JSL Module_MainRouting` at the frame hook:
	gameModes []byte
	// Overworld_DrawMap16_Persist; see emitMap16Update:
	fnDrawMap16 uint32
	// the routines and objects that reveal the secrets under objects lifted remotely; see emitMap16Update:
	reveal owRevealROM
	// RevealPotItem, and whether it is the pot shuffle's; see emitManipUpdate:
	fnRevealPot uint32
	potHooked   bool
	// UpdateTilemapWithCommonObject; see emitFlyingTilesErase:
	fnEraseTile uint32
	// RoomDraw_16x16Single and an RTL in its bank; see emitManipPending:
	fnRoomDraw, fnBank01RTL uint32
	// the instruction that loads the bank of Link's graphics; see emitNMIHooks:
	linkGfxBankIns []byte
	// the listing of the SRAM stub is written here while the blocks are written:
	text io.Writer

	// init is the init code called from $00:802F; see emitInit:
	init romBlock
	// the SRAM stub that the init code copies to SRAM; see emitSRAMStub:
	sramStub romBlock
	// the trampoline called by the frame hook; see emitPreMain:
	preMain romBlock
	// called by generated update routines through the SRAM stub; see emitMap16Update, emitManipUpdate, emitOpenChests
	// emitFlyingTilesErase and emitKillDeadEnemies:
	map16Update, manipUpdate, openChests, flyingTiles, killEnemies romBlock
	// the routine preMain calls to capture the local player's sprites and draw the remote players, and the tables it
	// reads (in the same bank); see emitRemoteFrame:
	remoteFrame       romBlock
	remoteFrameAddr   uint32
	remoteFrameTables romBlock
	remoteTables      remoteFrameTables
	// the NMI hooks; see emitNMIHooks:
	nmiHooks                                                          romBlock
	nmiHookLate, nmiHookEarly, nmiHookFollower, nmiHookFollowerBottom uint32
	// called by the NMI hooks; see emitNMIUpload:
	nmiUpload romBlock
	// the hook in Overworld_HandleOverlaysAndBombDoors that applies staged map16 changes, and the routine it jumps to
	// when done if a randomizer had hooked the same instructions (0: it runs them itself); see emitMap16StageHook:
	map16StageHook romBlock
	stageChain     uint32
	// the hook in Dungeon_LoadRoom that applies staged manipulable objects; see emitManipStageHook:
	manipStageHook romBlock
	// the hook at the end of DeleteRupeeTile that logs the rupees deleted; see emitRupeeHook:
	rupeeHook romBlock
	// called by preMain; see emitManipPending:
	manipPending romBlock
	// called by the manip stage hook and manipPending:
	manipStageObject, manipStageBlock, manipPendingBlock romBlock
	// the routine the HUD hook calls; see emitHUDCheck:
	hudCheck romBlock
	// called by remoteFrame; see emitDyingEnemiesList and emitNearDyingEnemySub:
	captureDyingList romBlock
	// the NMI entry hook that counts NMI frames, and the routine it jumps to when done if a randomizer had hooked the
	// same instructions (0: it runs them itself); see emitNMICount:
	nmiCount      romBlock
	nmiCountChain uint32
	// the address NMI reads the music request from, or 0 if the music can't be disabled; see music.go:
	musicReq uint32
	// the SPC tracks the randomizer's extended tracks fall back to; see musicFallbacksFor:
	musicFbs []musicFallback
}

// patchRoutine emits a block's code at its address:
type patchRoutine struct {
	block *romBlock
	emit  func(a *asm.Emitter) error
}

func (r *patchROM) blocks() (b []*romBlock) {
	for _, rt := range r.routines() {
		b = append(b, rt.block)
	}
	return
}

// routines lists the blocks with the code to emit for each, given the addresses of the other blocks.
func (r *patchROM) routines() []patchRoutine {
	return []patchRoutine{
		{&r.init, func(a *asm.Emitter) error {
			r.emitInit(a)
			return nil
		}},
		{&r.sramStub, func(a *asm.Emitter) error {
			s := asm.NewEmitter(make([]byte, sramStubEnd-sramStubAddr), r.text != nil)
			s.SetBase(sramStubAddr)
			emitSRAMStub(s, r.map16Update.addr, r.manipUpdate.addr, r.openChests.addr, r.flyingTiles.addr, r.killEnemies.addr)
			if err := s.Finalize(); err != nil {
				return err
			}
			if r.text != nil {
				_ = s.WriteTextTo(r.text)
			}
			a.Comment(fmt.Sprintf("SRAM stub, copied to $%06x by the init code:", sramStubAddr))
			a.EmitBytes(s.Bytes())
			return nil
		}},
		{&r.preMain, func(a *asm.Emitter) error {
			emitPreMain(a, r.gameModes, r.remoteFrameAddr, r.manipPending.addr)
			return nil
		}},
		{&r.map16Update, func(a *asm.Emitter) error {
			return emitMap16Update(a, r.fnDrawMap16, r.reveal)
		}},
		{&r.manipUpdate, func(a *asm.Emitter) error {
			emitManipUpdate(a, r.fnRoomDraw, r.fnBank01RTL, r.fnRevealPot, r.reveal.fnSpawn, r.potHooked)
			return nil
		}},
		{&r.openChests, func(a *asm.Emitter) error {
			emitOpenChests(a)
			return nil
		}},
		{&r.flyingTiles, func(a *asm.Emitter) error {
			emitFlyingTilesErase(a, r.fnEraseTile)
			return nil
		}},
		{&r.killEnemies, func(a *asm.Emitter) error {
			emitKillDeadEnemies(a)
			return nil
		}},
		{&r.hudCheck, func(a *asm.Emitter) error {
			emitHUDCheck(a)
			return nil
		}},
		{&r.remoteFrameTables, func(a *asm.Emitter) error {
			r.remoteTables = emitRemoteFrameTables(a)
			return nil
		}},
		{&r.remoteFrame, func(a *asm.Emitter) error {
			r.remoteFrameAddr = emitRemoteFrame(a, r.remoteTables, r.captureDyingList.addr)
			return nil
		}},
		{&r.nmiHooks, func(a *asm.Emitter) error {
			r.nmiHookLate, r.nmiHookEarly, r.nmiHookFollower, r.nmiHookFollowerBottom = emitNMIHooks(a, r.nmiUpload.addr)
			return nil
		}},
		{&r.nmiUpload, func(a *asm.Emitter) error {
			emitNMIUpload(a, r.linkGfxBankIns)
			return nil
		}},
		{&r.map16StageHook, func(a *asm.Emitter) error {
			emitMap16StageHook(a, r.stageChain)
			return nil
		}},
		{&r.manipStageHook, func(a *asm.Emitter) error {
			emitManipStageHook(a, r.manipStageObject.addr, r.manipStageBlock.addr)
			return nil
		}},
		{&r.rupeeHook, func(a *asm.Emitter) error {
			emitRupeeHook(a)
			return nil
		}},
		{&r.manipPending, func(a *asm.Emitter) error {
			emitManipPending(a, r.fnRoomDraw, r.fnBank01RTL, r.manipPendingBlock.addr)
			return nil
		}},
		{&r.manipStageObject, func(a *asm.Emitter) error {
			emitManipStageObject(a)
			return nil
		}},
		{&r.manipStageBlock, func(a *asm.Emitter) error {
			emitManipStageBlock(a)
			return nil
		}},
		{&r.manipPendingBlock, func(a *asm.Emitter) error {
			emitManipPendingBlock(a)
			return nil
		}},
		{&r.captureDyingList, func(a *asm.Emitter) error {
			emitDyingEnemiesList(a)
			return nil
		}},
		{&r.nmiCount, func(a *asm.Emitter) error {
			emitNMICount(a, r.nmiCountChain, r.musicReq, r.musicFbs)
			return nil
		}},
	}
}

// emitInit emits the init code, called from $00:802F with JSL (or JML in FastROM randomizers) on reset. It copies the
// SRAM stub and the patch signature to SRAM, builds the capture tables and then runs the code it was patched over.
func (r *patchROM) emitInit(a *asm.Emitter) {
	a.AssumeSEP(0x30)
	a.Label("o2Init")
	a.Comment("FastROM: the patch's routines run from banks $80+ at 6 master clocks per access; vanilla code runs from banks")
	a.Comment("$00..$1F, which are not affected (randomizers enable it themselves):")
	a.LDA_imm8_b(0x01)
	a.STA_long(0x00420D)
	a.PHP()
	a.PHB()
	a.REP(0x30)
	a.Comment("copy the SRAM stub to SRAM:")
	emitMVNCopy(a, r.sramStub.addr, sramStubAddr, sramStubEnd-sramStubAddr)
	a.Comment("copy the patch signature to SRAM:")
	emitMVNCopy(a, patchSignatureROMAddr, patchSignatureAddr, patchSignatureSize)
	emitInitSRAMZero(a)
	a.Comment("no optional features until a client turns them on (see runtiming.go):")
	a.SEP(0x20)
	a.LDA_imm8_b(0x00)
	a.STA_long(gatesAddr)
	a.REP(0x20)
	emitRemoteInit(a)
	emitMap16StageInit(a)
	emitManipStageInit(a)
	emitRupeeInit(a)
	a.PLB()
	a.PLP()
	a.Comment("the code patched over at $00:802F:")
	a.EmitBytes(r.code802F)
	// NOTE: in FastROM randomizer, this will never be reached because its 802F code JMLs back to 8034:
	a.RTL()
}

// emitMVNCopy copies size bytes from src to dst with MVN. A, X and Y must be 16-bit. Leaves DB set to dst's bank.
func emitMVNCopy(a *asm.Emitter, src, dst, size uint32) {
	a.LDX_imm16_w(uint16(src))
	a.LDY_imm16_w(uint16(dst))
	a.LDA_imm16_w(uint16(size - 1))
	a.MVN(uint8(dst>>16), uint8(src>>16))
}

// maxBlockSize is the most bytes a block may assemble to:
const maxBlockSize = 0x2000

// measure assembles every block with placeholder addresses to find its size.
func (r *patchROM) measure() (err error) {
	r.init.name = "init"
	r.sramStub.name = "SRAM stub"
	r.preMain.name = "preMain"
	r.map16Update.name = "map16Update"
	r.manipUpdate.name = "manipUpdate"
	r.openChests.name = "openChests"
	r.flyingTiles.name = "flyingTilesErase"
	r.killEnemies.name = "killDeadEnemies"
	r.remoteFrame.name = "remoteFrame"
	r.hudCheck.name = "HUD check"
	r.remoteFrameTables.name = "remoteFrame tables"
	r.nmiUpload.name = "NMI upload"
	r.nmiHooks.name = "NMI hooks"
	r.map16StageHook.name = "map16 stage hook"
	r.manipStageHook.name = "manip stage hook"
	r.rupeeHook.name = "rupee hook"
	r.manipPending.name = "manip pending"
	r.manipStageObject.name = "manip stage object"
	r.manipStageBlock.name = "manip stage block"
	r.manipPendingBlock.name = "manip pending block"
	r.captureDyingList.name = "capture dying list"
	r.nmiCount.name = "NMI count"

	for _, rt := range r.routines() {
		a := asm.NewEmitter(make([]byte, maxBlockSize), false)
		a.SetBase(0x008000)
		if err = rt.emit(a); err != nil {
			return fmt.Errorf("%s: %w", rt.block.name, err)
		}
		if err = a.Finalize(); err != nil {
			return fmt.Errorf("%s: %w", rt.block.name, err)
		}
		rt.block.size = uint32(a.Len())
	}
	return
}

// write assembles every block at the address allocateROM placed it at and writes it to the ROM. The blocks that are
// called by others are emitted first, so that their entry points are known.
func (r *patchROM) write(rom *snes.ROM, text io.Writer) (err error) {
	r.text = text
	defer func() { r.text = nil }()

	list := r.routines()
	slices.SortStableFunc(list, func(x, y patchRoutine) int {
		first := func(b *romBlock) int {
			switch b {
			case &r.remoteFrameTables:
				return 0
			case &r.remoteFrame:
				return 1
			}
			return 2
		}
		return first(x.block) - first(y.block)
	})
	for _, rt := range list {
		b := rt.block
		_, _ = fmt.Fprintf(text, "; %s: $%06x..$%06x ($%x bytes)\n", b.name, b.addr, b.addr+b.size-1, b.size)
		var pak uint32
		if pak, err = lorom.BusAddressToPak(b.addr); err != nil {
			return
		}
		a := asm.NewEmitter(rom.Slice(pak, b.size), true)
		a.SetBase(b.addr)
		if err = rt.emit(a); err != nil {
			return fmt.Errorf("%s: %w", b.name, err)
		}
		if err = a.Finalize(); err != nil {
			return fmt.Errorf("%s: %w", b.name, err)
		}
		if uint32(a.Len()) != b.size {
			return fmt.Errorf("%s: assembled $%x bytes at $%06x but measured $%x", b.name, a.Len(), b.addr, b.size)
		}
		_ = a.WriteTextTo(text)
	}
	return
}

// emitLinkOAMCopy copies Link's OAM entries to linkOAMCopyAddr for o2 to read. It runs right after the module drew
// them. Reading them from the OAM buffer in WRAM races with the next frame's ClearOAMBuffer, which sets the Y
// coordinates of all entries to $F0 and made Link disappear for alttpo players. o2 may still read the copy while it
// is being written, which at worst mixes two consecutive frames' entries.
//
// Cycles (cycles_test.go, with the gate test and the manipPending call before it): 28 with the sprites gate off, 235
// with it on, 478 with a follower in the last OAM entry emitFollowerCopy looks at.
func emitLinkOAMCopy(a *asm.Emitter) {
	a.Comment("copy Link's OAM entries to SRAM before the next frame clears them, with DMA channel 5 from the WRAM port")
	a.Comment("(neither the game nor randomizers use channel 5); the copies are contiguous in SRAM:")
	a.PHP()
	a.PHB()
	a.Comment("DB = this bank: the IO registers, WRAM $0000..$1FFF:")
	a.PHK()
	a.PLB()
	a.REP(0x20)
	a.SEP(0x10)
	a.LDA_abs(0x0352)
	a.STA_long(linkOAMCopyAddr + linkOAMCopyStart)
	a.Comment("B bus $2180 (WMDATA) to the A bus, to the copy's OAM entries:")
	a.LDA_imm16_w(0x8080)
	a.STA_abs(0x4350)
	a.LDA_imm16_w(uint16((linkOAMCopyAddr + linkOAMCopyEntries) & 0xFFFF))
	a.STA_abs(0x4352)
	a.LDX_imm8_b(uint8(linkOAMCopyAddr >> 16))
	a.STX_abs(0x4354)
	a.LDX_imm8_b(0x00)
	a.STX_abs(0x2183)
	a.LDA_abs(0x0352)
	a.CLC()
	a.ADC_imm16_w(0x0800)
	a.STA_abs(0x2181)
	a.LDA_imm16_w(linkOAMCount * 4)
	a.STA_abs(0x4355)
	a.LDX_imm8_b(0x20)
	a.STX_abs(0x420B)
	a.Comment("extended attributes:")
	a.LDA_abs(0x0352)
	a.LSR()
	a.LSR()
	a.CLC()
	a.ADC_imm16_w(0x0A20)
	a.STA_abs(0x2181)
	a.LDA_imm16_w(linkOAMCount)
	a.STA_abs(0x4355)
	a.STX_abs(0x420B)
	a.Comment("Link's pose, which PrepareOAMForTransfer computes this frame's graphics DMA source addresses from:")
	a.LDA_imm16_w(linkOAMCopyPoseWRAM)
	a.STA_abs(0x2181)
	a.LDA_imm16_w(linkOAMCopyPoseSize)
	a.STA_abs(0x4355)
	a.STX_abs(0x420B)
	emitFollowerCopy(a)
	a.PLB()
	a.PLP()
}

// followerOAMRegions are the OAM indexes Follower_AnimateMovement_preserved draws the follower into, for each
// sort_sprites_setting ($0FB3): kTagalongDraw_SprOffs0 (the follower in front of Link) and kTagalongDraw_SprOffs1,
// divided by 4. Its chr $22 entry is one of the first 4 of either: chr $20 before it, and before that the two entries
// of the water ripples or grass under its feet when it is in shallow water or tall grass.
var followerOAMRegions = [2][2]uint16{{0x5C, 0x70}, {0x30, 0x44}}

// emitFollowerCopy copies the follower's sprites to linkOAMCopyFollower: it looks for the follower's chr $22 entry
// (name table 0, on screen) among the OAM entries the follower may be drawn into (followerOAMRegions), and copies it,
// the entry before it, their extended attributes, dma_var6 and dma_var7. Called from emitLinkOAMCopy with DB = $00,
// A 16-bit; leaves A and X 16-bit.
//
// Cycles: about 20 without a follower, at most about 250 with one (cycles_test.go, lagcheck_test.go).
func emitFollowerCopy(a *asm.Emitter) {
	f := func(o uint32) uint32 { return linkOAMCopyAddr + linkOAMCopyFollower + o }
	regions := followerOAMRegions
	a.Comment("the follower's sprites, if it has any drawn on screen:")
	a.REP(0x30)
	a.LDA_long(0x7EF3CC)
	a.AND_imm16_w(0x00FF)
	a.BEQ("lfc_none")
	a.CMP_imm16_w(followerCount)
	a.BCC("lfc_follower")
	a.Label("lfc_none")
	a.SEP(0x20)
	a.LDA_imm8_b(0x00)
	a.JMP_abs("lfc_done")
	a.AssumeREP(0x30)
	a.Label("lfc_follower")
	a.Comment("X = the byte offset of the first region's first entry, for sort_sprites_setting:")
	a.LDX_imm16_w(regions[0][0] << 2)
	a.LDA_abs(0x0FB3)
	a.AND_imm16_w(0x00FF)
	a.BEQ("lfc_look")
	a.LDX_imm16_w(regions[1][0] << 2)
	a.Label("lfc_look")
	a.SEP(0x20)
	a.Comment("the first 4 entries of each region: chr $22 in name table 0, on screen (ClearOAMBuffer leaves the chrs")
	a.Comment("of the last frame, with Y = $F0):")
	for i := 0; i < 8; i++ {
		d := uint16(i&3) << 2
		if i >= 4 {
			d += (regions[0][1] - regions[0][0]) << 2
		}
		next := fmt.Sprintf("lfc_next%d", i)
		a.LDA_abs_x(0x0802 + d)
		a.CMP_imm8_b(0x22)
		a.BNE(next)
		a.LDA_abs_x(0x0803 + d)
		a.LSR()
		a.BCS(next)
		a.LDA_abs_x(0x0801 + d)
		a.CMP_imm8_b(0xF0)
		a.BEQ(next)
		a.REP(0x21)
		a.TXA()
		a.ADC_imm16_w(d)
		a.TAX()
		a.JMP_abs("lfc_found")
		a.AssumeSEP(0x20)
		a.Label(next)
	}
	a.JMP_abs("lfc_none")
	a.AssumeREP(0x20)

	a.Label("lfc_found")
	a.LDA_abs_x(0x0800)
	a.STA_long(f(lfcEntries + 4))
	a.LDA_abs_x(0x0802)
	a.STA_long(f(lfcEntries + 6))
	a.Comment("the entry before it, if it is chr $20 in name table 0:")
	a.LDA_abs_x(0x07FE)
	a.AND_imm16_w(0x01FF)
	a.CMP_imm16_w(0x0020)
	a.BNE("lfc_no20")
	a.LDA_abs_x(0x07FC)
	a.STA_long(f(lfcEntries + 0))
	a.LDA_abs_x(0x07FE)
	a.STA_long(f(lfcEntries + 2))
	a.BRA("lfc_ext")
	a.Label("lfc_no20")
	a.LDA_imm16_w(0xF000)
	a.STA_long(f(lfcEntries + 0))
	a.Label("lfc_ext")
	a.Comment("X = the OAM index; the extended attributes of both entries:")
	a.TXA()
	a.LSR()
	a.LSR()
	a.TAX()
	a.LDA_abs_x(0x0A1F)
	a.STA_long(f(lfcExt))
	a.SEP(0x20)
	a.TXA()
	a.STA_long(f(lfcIndex))
	a.LDA_abs(0x0AE8)
	a.STA_long(f(lfcDMA))
	a.LDA_abs(0x0AEA)
	a.STA_long(f(lfcDMA + 1))
	a.LDA_long(0x7EF3CC)
	a.Label("lfc_done")
	a.STA_long(f(lfcFollower))
	a.REP(0x20)
	a.Comment("emitLinkOAMCopy's PLP restores the index registers' width:")
	a.AssumeSEP(0x10)
}

func (p *Patcher) readAt(busAddr uint32) {
	p.r = p.rom.BusReader(busAddr)
}

func (p *Patcher) read(length int) (d []byte, err error) {
	d = make([]byte, length)
	t := 0
	for t < len(d) {
		var n int
		n, err = p.r.Read(d[t:])
		if err != nil {
			return
		}
		t += n
	}
	return
}
