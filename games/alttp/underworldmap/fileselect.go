package underworldmap

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"sync"
)

// The file select ($01), copying ($02), erasing ($03) and naming ($04) a file, run by the game's own modules in an
// emulator of their own (whose InitializeTilesets loads the sprite sheets, which the screens' sprites use), from a
// player's cursors and the parts of their save files the screens show. The modules are run from their start a frame
// at a time with the NMI's updates, as the game runs them, to the state the player is in: through the file select
// to its menu, then into the module the player is in, making the choices the player made on the way (the file to
// copy and the one to copy it to, the file to erase) by pressing A at them; then a frame with the player's cursor.
// The screen is the emulator's PPU: its VRAM, CGRAM and OAM, and the registers the NMI writes from WRAM.

// FileSelectState is a player's state in the file select's modules.
type FileSelectState struct {
	// Module and SubModule are $10 and $11, SubSubModule $B0:
	Module, SubModule, SubSubModule uint8
	// Cursors are $C8-$CD: the cursor ($C8), and in copying, the file to copy ($CC, times 2) and where to ($CA);
	// NameEntry is $0B10-$0B16 and NameScroll $0630, the name entry's cursors and the scroll of its characters;
	// NameSlot is $0200, the save slot being named (its offset in SRAM):
	Cursors    [6]uint8
	NameEntry  [7]uint8
	NameScroll uint16
	NameSlot   uint16
	// SaveFiles are the cart's SRAM from $700000, the 3 save slots (0x500 bytes each) as far as the player sent
	// them: what the screens show of them (see the game's menustate.go).
	SaveFiles []byte
	// Frame is the frame counter ($1A) to draw at, which animates the fairy and blinks the copy's header (its bits
	// 3-5 matter):
	Frame uint8
}

// PPUScreen is the PPU as a screen shows it: VRAM, CGRAM, the OAM (the low table, then the high table) and the
// registers that set it up.
type PPUScreen struct {
	VRAM  [0x10000]byte
	CGRAM [0x100]uint16
	OAM   [0x220]byte
	// BGMODE, BG1SC-BG3SC, BG12NBA, BG34NBA, OBSEL, TM, TS, INIDISP, CGWSEL, CGADSUB, and the scroll of BG1-BG3
	// (x, y):
	BGMode, BG12NBA, BG34NBA, OBSel, TM, TS, IniDisp, CGWSel, CGADSub uint8
	BGSC                                                              [3]uint8
	Scroll                                                            [3][2]uint16
	// Split is the scanline from which BG3's scroll is SplitScroll (the name entry's characters, which an IRQ
	// scrolls on their own), or 0:
	Split       int
	SplitScroll [2]uint16
}

// FileSelect is the file select's emulator, made the first time it's needed.
type fileSelect struct {
	once sync.Once
	e    *emu
	err  error
	memo map[uint64]*PPUScreen
	// randoChecksum is whether the ROM checks the first slot with z3randomizer's checksum (randoSaveSum):
	randoChecksum bool
}

// maxFileSelectScreens is the most screens kept drawn:
const maxFileSelectScreens = 16

// the cart's SRAM: 3 save slots of saveSlotSize and their backup copies from $F00:
const (
	saveSlotSize   = 0x500
	saveSlots      = 3
	saveBackupOffs = 0xF00
	saveChecksum   = 0x4FE
)

// FileSelect returns the screen of a player in the file select's modules in state st.
func (m *Menus) FileSelect(st FileSelectState) (*PPUScreen, error) {
	if st.Module < 0x01 || st.Module > 0x04 {
		return nil, fmt.Errorf("underworldmap: module $%02x isn't the file select's", st.Module)
	}
	fs := &m.fileSelect
	fs.once.Do(func() {
		fs.memo = make(map[uint64]*PPUScreen)
		e, err := newEmuWith(m.rom, m.e.a, true)
		if err != nil {
			fs.err = err
			return
		}
		// the palettes the intro loads (with the texts' pointers), some of which the file select keeps:
		if err = e.callLong(e.a.createTextPointers); err != nil {
			fs.err = fmt.Errorf("underworldmap: the intro's palettes: %w", err)
			return
		}
		// which the intro's fade in brings from the auxiliary palette buffer to the main one:
		copy(e.sys.WRAM[0xC500:0xC700], e.sys.WRAM[0xC300:0xC500])
		// z3randomizer's NMI uploads Link's graphics from the bank in $BC (PlayerSpriteBank, for its custom player
		// sprites; LDA $BC where the game has LDA #$10), which its init sets to $10, where they are:
		if o := int(romOffset(e.a.doNMIUpdates + 0x21)); o+2 <= len(e.sys.ROM) && e.sys.ROM[o] == 0xA5 && e.sys.ROM[o+1] == 0xBC {
			e.sys.WRAM[0xBC] = 0x10
		}
		// the font, which the JP version's intro decompresses into $7E2000 and the file select copies from there:
		if pc := e.a.decompressFont; pc != 0 {
			if err = e.callLong(pc); err != nil {
				fs.err = fmt.Errorf("underworldmap: the font: %w", err)
				return
			}
		}
		e.snapWRAM, e.snapPPU = e.sys.WRAM, *e.ppu
		fs.e = e
		fs.randoChecksum = bytes.Contains(m.rom, randoValidateSRAM)
	})
	if fs.err != nil {
		return nil, fs.err
	}
	key := hashBytes([]byte{st.Module, st.SubModule, st.SubSubModule, byte(st.NameScroll), byte(st.NameScroll >> 8),
		byte(st.NameSlot), byte(st.NameSlot >> 8), st.Frame & 0x38}, st.Cursors[:], st.NameEntry[:], slice(st.SaveFiles, 0, saveSlots*saveSlotSize))
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := fs.memo[key]; ok {
		return s, nil
	}
	s, err := fs.run(&st)
	if err != nil {
		return nil, err
	}
	if len(fs.memo) >= maxFileSelectScreens {
		clear(fs.memo)
	}
	fs.memo[key] = s
	return s, nil
}

// writeSaveFiles writes the save files of st into the cart's SRAM, each in use with a good checksum, so that the
// file select takes them. A slot not in use is kept as sent: z3randomizer keeps the file's name where the second
// slot starts (ExtendedFileNameSRAM, $700500), which its file select shows.
func (fs *fileSelect) writeSaveFiles(st *FileSelectState) {
	sram := fs.e.sys.SRAM[:]
	clear(sram[:0x2000])
	for k := 0; k < saveSlots; k++ {
		o := k * saveSlotSize
		slot := sram[o : o+saveSlotSize]
		copy(slot, slice(st.SaveFiles, o, saveSlotSize))
		if binary.LittleEndian.Uint16(slot[fs.e.a.saveMark:]) != 0x55AA {
			continue
		}
		if k == 0 && fs.randoChecksum {
			// once its data, where the other slots are, is in:
			defer func() { binary.LittleEndian.PutUint16(slot[saveChecksum:], 0x5A5A-randoSaveSum(sram)) }()
			continue
		}
		sum := uint16(0)
		for i := 0; i < saveChecksum; i += 2 {
			sum += binary.LittleEndian.Uint16(slot[i:])
		}
		binary.LittleEndian.PutUint16(slot[saveChecksum:], 0x5A5A-sum)
		copy(sram[saveBackupOffs+o:], slot)
	}
}

// z3randomizer keeps one file, in the first slot, and its own save data from $700500 to $7014FF (where the other
// slots are in the vanilla game; ExtendedSaveDataSRAM), which its checksum adds up too, with the carries
// (ValidateSRAM: CLC once, then ADC from the last word to the first of the slot, then of its data). A file whose
// checksum is bad it replaces with its backup, which the emulator doesn't have.
var randoValidateSRAM = []byte{0xC2, 0x30, 0x7B, 0x18, 0xA2, 0xFC, 0x04, 0x7F, 0x00, 0x00, 0x70, 0xCA, 0xCA, 0x10, 0xF8,
	0xA2, 0xFE, 0x0F, 0x7F, 0x00, 0x05, 0x70, 0xCA, 0xCA, 0x10, 0xF8}

// randoSaveSum is what z3randomizer's ValidateSRAM adds up of sram.
func randoSaveSum(sram []byte) uint16 {
	a, c := uint32(0), uint32(0)
	add := func(o int) {
		a += uint32(binary.LittleEndian.Uint16(sram[o:])) + c
		c, a = a>>16, a&0xFFFF
	}
	for o := 0x4FC; o >= 0; o -= 2 {
		add(o)
	}
	for o := 0x500 + 0xFFE; o >= 0x500; o -= 2 {
		add(o)
	}
	return uint16(a)
}

// frame runs a frame of the module in $10, pressing newH and newL ($F4, $F6), with the OAM buffer cleared first as
// the game's main loop clears it.
func (fs *fileSelect) frame(newH, newL uint8) error {
	w := fs.e.sys.WRAM[:]
	w[0xF0], w[0xF2], w[0xF4], w[0xF6] = newH, newL, newH, newL
	for i := 0; i < 0x80; i++ {
		w[0x0801+i*4] = 0xF0
	}
	// the frame counter, which some screens blink by:
	w[0x1A]++
	return fs.e.call(fs.e.pcModuleFrame)
}

// sub is US 1.0's file select submodule n in the version of the game run (see romAddresses.fileSelectSteps): n for
// US, one less for JP, which has no submodule uploading the background.
func (fs *fileSelect) sub(n uint8) uint8 { return n - 1 + fs.e.a.fileSelectSteps }

// until runs frames until the module is m at submodule sub, at most n.
func (fs *fileSelect) until(m, sub uint8, n int) error {
	w := fs.e.sys.WRAM[:]
	for i := 0; i < n; i++ {
		if w[0x10] == m && w[0x11] == sub {
			return nil
		}
		if err := fs.frame(0, 0); err != nil {
			return err
		}
	}
	return fmt.Errorf("underworldmap: the file select never got to module $%02x submodule $%02x (at $%02x $%02x)",
		m, sub, w[0x10], w[0x11])
}

// pressAt sets the cursor $C8 to c for a couple of frames, as a player's cursor stays on what they choose (the
// screens draw over their first frames), then presses A for a frame.
func (fs *fileSelect) pressAt(c uint8) error {
	for i := 0; i < 2; i++ {
		fs.e.sys.WRAM[0xC8] = c
		if err := fs.frame(0, 0); err != nil {
			return err
		}
	}
	fs.e.sys.WRAM[0xC8] = c
	return fs.frame(0, 0x80)
}

// run runs the file select's modules to state st and returns the screen.
func (fs *fileSelect) run(st *FileSelectState) (*PPUScreen, error) {
	e := fs.e
	e.restore()
	// BG1-BG3's chrs as Intro_InitializeBackgroundSettings sets them up, which the emulator doesn't run, and the
	// screens may change (z3randomizer's file select has BG3 use BG1's, where its font is):
	e.ppu.Regs[0x0B], e.ppu.Regs[0x0C] = 0x22, 0x07
	fs.writeSaveFiles(st)
	w := e.sys.WRAM[:]
	// the screens as the title screen leaves them (Intro_InitializeBackgroundSettings and the title's own): Mode 1
	// with BG3's priority, BG1, BG3 and the sprites on the main screen, the subscreen adding (black):
	w[0x94], w[0x1C], w[0x1D], w[0x99], w[0x9A] = 0x09, 0x15, 0x00, 0x02, 0x22
	w[0x10], w[0x11], w[0xB0] = 0x01, 0x00, 0x00
	// the file select's menu:
	if err := fs.until(0x01, fs.sub(0x05), 32); err != nil {
		return nil, err
	}
	cursor := st.Cursors[0]
	switch st.Module {
	case 0x02:
		// copying: chosen from the menu, then the file to copy, then where to:
		if err := fs.pressAt(3); err != nil {
			return nil, err
		}
		if err := fs.until(0x02, fs.sub(0x03), 32); err != nil {
			return nil, err
		}
		if st.SubModule >= fs.sub(0x04) {
			if err := fs.pressAt(st.Cursors[4] >> 1); err != nil {
				return nil, err
			}
		}
		if st.SubModule >= fs.sub(0x05) {
			// the target's place among the two others:
			if err := fs.pressAt(copyTargetChoice(st.Cursors[4]>>1, st.Cursors[2]>>1)); err != nil {
				return nil, err
			}
		}
	case 0x03:
		// erasing: chosen from the menu, then the file:
		if err := fs.pressAt(4); err != nil {
			return nil, err
		}
		if err := fs.until(0x03, fs.sub(0x03), 32); err != nil {
			return nil, err
		}
		if st.SubModule >= fs.sub(0x04) {
			if err := fs.pressAt(st.SubSubModule); err != nil {
				return nil, err
			}
		}
	case 0x04:
		// naming the file of the slot the player chose (an empty one, which the menu sends to the naming):
		slot := uint8(st.NameSlot / saveSlotSize)
		if slot >= saveSlots {
			slot = 0
		}
		o := int(slot) * saveSlotSize
		clear(e.sys.SRAM[o : o+saveSlotSize])
		if err := fs.pressAt(slot); err != nil {
			return nil, err
		}
		if err := fs.until(0x04, fs.sub(0x03), 32); err != nil {
			return nil, err
		}
		// the name entered so far, drawn as NameFile_DrawSelectedCharacter draws each character:
		// (6 characters, 4 in the JP version, up to the slot's mark; 12 in z3randomizer's, see z3NamePositions):
		a := e.a
		n := (a.saveMark - 0x3D9) / 2
		if e.z3Name != nil {
			n = len(e.z3Name)
		}
		for k := 0; k < n; k++ {
			// where the character is kept: the slot's name; in z3randomizer's, at X = the slot's offset + k*2, the
			// vanilla name below 8 and ExtendedFileNameSRAM ($700500) from 8 (ReadCharacterFromPlayerName):
			at := o + 0x3D9 + k*2
			v := int(a.nameVRAM) + k*2
			if e.z3Name != nil {
				if x := o + k*2; x >= 8 {
					at = z3ExtendedFileName + x
				}
				v = 0x6000 | int(e.z3Name[k])
			}
			if at+2 > len(st.SaveFiles) || at+2 > len(e.sys.SRAM) {
				continue
			}
			chr := binary.LittleEndian.Uint16(st.SaveFiles[at:])
			if chr == a.nameBlank || chr == 0 && a.nameBlank == 0x00A9 {
				// a blank, which the screen leaves as it was drawn (0 too in the US version; in the JP version it's
				// the first character):
				continue
			}
			binary.LittleEndian.PutUint16(e.sys.SRAM[at:], chr)
			e.setVRAMWord(v, a.nameAttr|chr)
			e.setVRAMWord(v+0x20, (a.nameAttr|chr)+0x10)
		}
		copy(w[0x0B10:], st.NameEntry[:])
		binary.LittleEndian.PutUint16(w[0x0630:], st.NameScroll)
	}
	if w[0x10] != st.Module {
		return nil, fmt.Errorf("underworldmap: the file select is at module $%02x, not $%02x", w[0x10], st.Module)
	}
	// a few frames in the state reached (some screens draw over two), then one at the player's cursor, at the frame
	// counter the view shows (the fairy's wings, the blinking):
	for i := 0; i < 2; i++ {
		w[0xC8] = cursor
		if st.Module == 0x04 {
			w[0x0B13], w[0x0B14] = 0, 0
		}
		if err := fs.frame(0, 0); err != nil {
			return nil, err
		}
	}
	w[0xC8] = cursor
	w[0x1A] = st.Frame - 1
	if st.Module == 0x04 {
		// the name entry's cursors hold, pressing nothing:
		w[0x0B13], w[0x0B14] = 0, 0
	}
	if err := fs.frame(0, 0); err != nil {
		return nil, err
	}
	return e.screen(), nil
}

// copyTargetChoice is the cursor of the file to copy to among those CopyFile_TargetSelectionAndBlink lists: the
// two other than the one copied, in order.
func copyTargetChoice(from, to uint8) uint8 {
	c := uint8(0)
	for k := uint8(0); k < saveSlots; k++ {
		if k == from {
			continue
		}
		if k == to {
			return c
		}
		c++
	}
	return 0
}

func (e *emu) setVRAMWord(addr int, v uint16) {
	o := addr * 2 & 0xFFFF
	e.ppu.VRAM[o], e.ppu.VRAM[o+1] = byte(v), byte(v>>8)
}

// screen returns the emulator's PPU as the next frame shows it: the NMI writes the registers from their WRAM copies.
func (e *emu) screen() *PPUScreen {
	w := e.sys.WRAM[:]
	r := &e.ppu.Regs
	s := &PPUScreen{
		VRAM:    e.ppu.VRAM,
		BGMode:  w[0x94],
		BG12NBA: r[0x0B],
		BG34NBA: r[0x0C],
		OBSel:   r[0x01],
		TM:      w[0x1C],
		TS:      w[0x1D],
		IniDisp: w[0x13],
		CGWSel:  w[0x99],
		CGADSub: w[0x9A],
		BGSC:    [3]uint8{r[0x07], r[0x08], r[0x09]},
	}
	if s.BGSC == [3]uint8{} {
		// as Intro_InitializeBackgroundSettings sets them up, which the emulator doesn't run:
		s.BGSC = [3]uint8{0x13, 0x03, 0x63}
	}
	for i := range s.CGRAM {
		s.CGRAM[i] = uint16(e.ppu.CGRAM[i*2]) | uint16(e.ppu.CGRAM[i*2+1])<<8
	}
	copy(s.OAM[:0x200], w[0x0800:0x0A00])
	copy(s.OAM[0x200:], w[0x0A00:0x0A20])
	u16 := func(o int) uint16 { return binary.LittleEndian.Uint16(w[o:]) }
	s.Scroll = [3][2]uint16{{u16(0x120), u16(0x124)}, {u16(0x11E), u16(0x122)}, {u16(0xE4), u16(0xEA)}}
	if w[0x128] != 0 {
		// the name entry's IRQ (at line 128 in US 1.0, 56 in JP 1.0): BG3 scrolled by $0630 from there, from the top:
		s.Split, s.SplitScroll = e.a.nameSplitLine, [2]uint16{u16(0x0630), 0}
	}
	return s
}

// z3randomizer's name entry (playername.asm) takes 12 characters, laid out by its CharacterPositions table in place
// of the game's (JP 1.0's .vram_position_low, $0C:DC82): its `JSL GetCharacterPosition` at $0C:DC90 replaces
// `ORA.w .vram_position_low,Y`, and GetCharacterPosition is `PHB : PHK : PLB : ORA.w CharacterPositions,Y : XBA : PLB :
// RTL`. The characters past the vanilla name's 4 are kept in ExtendedFileNameSRAM.
const (
	romZ3GetCharacterPositionSite = 0x0C_DC90
	z3NameLength                  = 12
	z3ExtendedFileName            = 0x500
)

// z3NamePositions returns the low bytes of the VRAM word addresses ($6000 | position) of z3randomizer's name
// characters, if rom has its name entry.
func z3NamePositions(rom []byte) *[z3NameLength]uint16 {
	if len(rom) < 0x8000 || rom[headerDestination] != 0x00 || rom[headerVersion] != 0 {
		return nil
	}
	o := romOffset(romZ3GetCharacterPositionSite)
	if int(o)+4 > len(rom) || rom[o] != 0x22 {
		return nil
	}
	fn := uint32(rom[o+1]) | uint32(rom[o+2])<<8 | uint32(rom[o+3])<<16
	f := romOffset(fn)
	if int(f)+6 > len(rom) || rom[f] != 0x8B || rom[f+1] != 0x4B || rom[f+2] != 0xAB || rom[f+3] != 0x19 {
		return nil
	}
	t := romOffset(fn&0xFF0000 | uint32(rom[f+4]) | uint32(rom[f+5])<<8)
	if int(t)+2*z3NameLength > len(rom) {
		return nil
	}
	p := new([z3NameLength]uint16)
	for k := range p {
		p[k] = binary.LittleEndian.Uint16(rom[int(t)+2*k:])
	}
	return p
}
