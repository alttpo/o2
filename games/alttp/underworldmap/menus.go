package underworldmap

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"

	"github.com/alttpo/snes/asm"
)

// Menus runs the game's own item menu and text routines for the Spectate views, so that a view draws a player's item
// menu and dialogs as their screen shows them, from a few bytes of the player's state rather than from their screen:
//
//   - the item menu ($0E $01, Module0E_01_ItemMenu): its tilemap, which the game builds in WRAM at $7E1000 and NMI
//     uploads to BG3's second screen (word $6800), from the save data, the item selected ($0202), the menu's state
//     ($0200), the flashing circle's timer ($0207), the bottle menu's row ($0205) and the dungeon ($040C);
//   - dialogs ($0E $02 and the other modules that run RenderText): the text box's border and character tilemap on
//     BG3's first screen (word $6000 on) and the characters' 2bpp tiles, which the game renders in WRAM at $7F0000 with
//     its variable width font and NMI uploads to word $7C00 (tiles $180-$1FD), from the message ($1CF0), how far it
//     is drawn ($1CD4, $1CD9, $1CDF) and the choice made ($1CE8), by following the player through the message (see
//     TextSession).
//
// The routines are found through RunInterface's table of Module0E's submodules (findInterfaceTable), which every
// version of the game has the same, so the menus and texts are those of the ROM the players run (a randomizer's
// own).
type Menus struct {
	mu  sync.Mutex
	rom []byte
	e   *emu
	// fileSelect runs the file select's modules (see fileselect.go):
	fileSelect fileSelect
	// the long addresses of Module0E_01_ItemMenu and RenderText:
	itemMenu, renderText uint32
	// owner is the text session whose state the emulator holds, nil after anything else ran:
	owner *TextSession
	// itemMemo are the item menus drawn, by what they were drawn from:
	itemMemo map[itemMenuKey]*[0x400]uint16
	// alt is where the randomizer's own text is, if the ROM has it (see FindAltText):
	alt   AltText
	altOK bool
	// rebuildHUD is RebuildHUD's long entry, if found (see hud.go), and hudMemo the HUDs drawn by what they were
	// drawn from:
	rebuildHUD   uint32
	rebuildHUDOK bool
	// rebuildHUDUpdate is RebuildHUD_update and rebuildHUDRTL the RTL it returns through, if found:
	rebuildHUDUpdate, rebuildHUDRTL uint32
	rebuildHUDUpdateOK              bool
	hudMemo                         map[hudKey]*[HUDWords]uint16
	// updateHUDFlag is z3randomizer's UpdateHUDFlag, a WRAM offset (see FindUpdateHUDFlag), and enemyDropIndicator
	// whether the HUD draws the Door Randomizer's EnemyDropIndicator:
	updateHUDFlag      uint32
	enemyDropIndicator bool
	// setOverlayIfLamp is z3randomizer's SetOverlayIfLamp, if the ROM has it (see lamp.go), and lampMemo its results:
	setOverlayIfLamp uint32
	lampOK           bool
	lampMemo         map[lampKey]bool
}

// AltText is where a randomizer's own text is: the z3randomizer base ROM (VT, door and overworld randomizers, SMZ3)
// writes the texts it makes up (the dungeon item notices, "This is a small key to Desert Palace", hints) to a buffer
// of its own (DialogBuffer) and sets a flag (AltTextFlag); its DialogOverride, which RenderText calls for each byte
// of the message, then reads the buffer in place of the message the game decompressed. Flag and Buffer are WRAM
// offsets ($7F5035 and $7F5700: $15035 and $15700).
type AltText struct {
	Flag, Buffer uint32
}

// AltTextSize is the size of the buffer: the text, ending with $7F.
const AltTextSize = 0x100

// FindAltText finds DialogOverride in rom, `LDA.l AltTextFlag : BEQ + : LDA.l DialogBuffer,X : RTL : + LDA.l
// $7F1200,X : RTL`, and returns where its flag and buffer are.
func FindAltText(rom []byte) (a AltText, ok bool) {
	for i := 0; i+16 <= len(rom); i++ {
		b := rom[i:]
		if b[0] != 0xAF || b[4] != 0xF0 || b[5] != 0x05 || b[6] != 0xBF || b[10] != 0x6B || b[11] != 0xBF ||
			b[12] != 0x00 || b[13] != 0x12 || b[14] != 0x7F || b[15] != 0x6B {
			continue
		}
		if b[3]&0xFE != 0x7E || b[9]&0xFE != 0x7E {
			continue
		}
		a.Flag = uint32(b[3]&1)<<16 | uint32(b[2])<<8 | uint32(b[1])
		a.Buffer = uint32(b[9]&1)<<16 | uint32(b[8])<<8 | uint32(b[7])
		if a.Buffer+AltTextSize > 0x20000 {
			continue
		}
		return a, true
	}
	return a, false
}

// NewMenus makes the menus' emulator for rom (the unpatched ROM the players run).
func NewMenus(rom []byte) (*Menus, error) {
	a, err := addressesFor(rom)
	if err != nil {
		return nil, err
	}
	t, ok := findInterfaceTable(rom)
	if !ok {
		return nil, errors.New("underworldmap: RunInterface's table not found")
	}
	e, err := newEmu(rom, a)
	if err != nil {
		return nil, err
	}
	// the messages' pointers, which the game builds as it starts (a JSL there, in every version of it):
	if o := romOffset(a.createTextPointers); int(o) >= len(rom) || rom[o] != 0x22 {
		return nil, fmt.Errorf("underworldmap: no text pointers routine at $%06x", a.createTextPointers)
	}
	if err = e.callLong(a.createTextPointers); err != nil {
		return nil, fmt.Errorf("underworldmap: text pointers: %w", err)
	}
	// z3randomizer's InitDungeonCounts: the dungeon counters' totals and the item counter's total, which its HUD draws from WRAM:
	if start, end, ok := findItemCountInit(rom); ok {
		if err = e.runFrom(start, end); err != nil {
			return nil, fmt.Errorf("underworldmap: counters' totals: %w", err)
		}
	}
	e.snapWRAM, e.snapPPU = e.sys.WRAM, *e.ppu
	m := &Menus{rom: rom, e: e, itemMenu: t[1], renderText: t[2], itemMemo: make(map[itemMenuKey]*[0x400]uint16)}
	m.alt, m.altOK = FindAltText(rom)
	m.rebuildHUD, m.rebuildHUDOK = findRebuildHUD(rom)
	if m.rebuildHUDOK {
		m.rebuildHUDUpdate, m.rebuildHUDRTL, m.rebuildHUDUpdateOK = findRebuildHUDUpdate(rom, m.rebuildHUD)
	}
	m.hudMemo = make(map[hudKey]*[HUDWords]uint16)
	m.updateHUDFlag = wramUpdateHUDFlag
	if a, ok := FindUpdateHUDFlag(rom); ok {
		m.updateHUDFlag = a & 0xFFFF
	}
	m.enemyDropIndicator = hasEnemyDropIndicator(rom)
	m.setOverlayIfLamp, m.lampOK = findSetOverlayIfLamp(rom)
	m.lampMemo = make(map[lampKey]bool)
	return m, nil
}

// findInterfaceTable finds RunInterface, `LDX $11 : LDA.l .low,X : STA $00 : LDA.l .high,X : STA $01 : LDA.l .bank,X :
// STA $02 : JML [$0000]`, and returns the long addresses of Module0E's first 12 submodules from its tables.
func findInterfaceTable(rom []byte) (t [12]uint32, ok bool) {
	for i := 0; i+22 <= len(rom); i++ {
		b := rom[i:]
		if b[0] != 0xA6 || b[1] != 0x11 || b[2] != 0xBF || b[6] != 0x85 || b[7] != 0x00 || b[8] != 0xBF ||
			b[12] != 0x85 || b[13] != 0x01 || b[14] != 0xBF || b[18] != 0x85 || b[19] != 0x02 || b[20] != 0xDC ||
			b[21] != 0x00 || b[22] != 0x00 {
			continue
		}
		at := func(o int) uint32 { return uint32(b[o]) | uint32(b[o+1])<<8 | uint32(b[o+2])<<16 }
		lo, hi, bank := at(3), at(9), at(15)
		for k := range t {
			l, h, bk := romOffset(lo)+uint32(k), romOffset(hi)+uint32(k), romOffset(bank)+uint32(k)
			if int(max(l, h, bk)) >= len(rom) {
				return t, false
			}
			t[k] = uint32(rom[l]) | uint32(rom[h])<<8 | uint32(rom[bk])<<16
		}
		return t, true
	}
	return t, false
}

// WRAM the menus' routines read and write:
const (
	wramMenuState    = 0x0200 // the item menu's state (overworld_map_state)
	wramMenuItem     = 0x0202 // the item selected (hud_cur_item)
	wramBottleRow    = 0x0205 // the bottle menu's row (bottle_menu_expand_row)
	wramFlashTimer   = 0x0207 // the flashing circle's timer (timer_for_flashing_circle)
	wramDungeon      = 0x040C // the dungeon (cur_palace_index_x2), $FF outside
	wramVRAMUpload   = 0x1000 // the item menu's tilemap buffer
	wramJoyHeldL     = 0x00F2 // joypad1L_last: A X L R held
	wramJoyNewH      = 0x00F4 // filtered_joypad_H: B Y Select Start Up Down Left Right pressed
	wramJoyNewL      = 0x00F6 // filtered_joypad_L: A X L R pressed
	wramTextTopLeft  = 0x1CD2 // text_msgbox_topleft: the box's top left, a BG3 tilemap word address
	wramTextRender   = 0x1CD4 // text_render_state
	wramTextModule   = 0x1CD8 // messaging_module: 0 initialize, 1 render, 2 the save options after death
	wramTextReadPos  = 0x1CD9 // dialogue_msg_read_pos
	wramTextScroll   = 0x1CDF // the scroll's line counter (byte_7E1CDF)
	wramTextChoice   = 0x1CE8 // choice_in_multiselect_box
	wramTextWait2    = 0x1CE9 // text_wait_countdown2: frames before a key is taken
	wramTextMessage  = 0x1CF0 // dialogue_message_index
	wramTextNumber   = 0x1CF2 // dialogue_number: the digits the Number command writes
	wramSaveData     = 0xF000 // the save data, $7EF000-$7EF4FF
	saveDataSize     = 0x500
	sramSlotSelected = 0x1FFE // the cart SRAM's word of the save slot loaded (srm_var1: 2, 4 or 6)
	sramName         = 0x3D9  // the player's name in a save slot, 6 words
)

// BG3's tilemap and the text's tiles in VRAM (word addresses):
const (
	vramBG3Map    = 0x6000
	vramBG3Map2   = 0x6800
	vramTextChr   = 0x7C00
	TextChrSize   = 0x7E0
	TextChrTile   = 0x180
	BG3ScreenSize = 0x400
)

// ItemMenuState is what the item menu is drawn from.
type ItemMenuState struct {
	// SRAM is the player's save data from $7EF000:
	SRAM []byte
	// Item, State, Timer and BottleRow are $0202, $0200, $0207 and $0205; Dungeon is $040C:
	Item, State, Timer, BottleRow uint8
	Dungeon                       uint16
}

type itemMenuKey struct {
	sram        uint64
	item, state uint8
	flash       bool
	dungeon     uint16
}

// maxItemMenus is the most item menus kept drawn:
const maxItemMenus = 256

// ItemMenu returns the item menu's tilemap (BG3's second screen, 32x32 words) as the game has it in state st.
func (m *Menus) ItemMenu(st ItemMenuState) (*[BG3ScreenSize]uint16, error) {
	// what the states draw: 0 clears the tilemap, 1 draws the menu, 2 brings it down; 3 and 4 draw the circle
	// flashing around the item selected, by the timer's bit 4; 5 and 6 take it up; 7-12 open and close the bottle
	// menu, drawn here open from 9 to 11:
	state := st.State
	switch {
	case state == 3:
		state = 4
	case state == 7 || state == 8 || state == 12:
		state = 4
	case state == 9 || state == 11:
		state = 10
	case state > 12:
		state = 4
	}
	k := itemMenuKey{sram: hashBytes(slice(st.SRAM, 0, saveDataSize)), item: st.Item, state: state,
		flash: st.Timer&0x10 != 0, dungeon: st.Dungeon}
	if state != 4 && state != 10 {
		k.flash = false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.itemMemo[k]; ok {
		return t, nil
	}
	e := m.e
	if m.owner != nil {
		// a text session's state, kept for it:
		m.owner.save()
		m.owner = nil
	}
	e.restore()
	w := e.sys.WRAM[:]
	writeSave(w, st.SRAM, 0, saveDataSize)
	w[wramMenuItem] = st.Item
	binary.LittleEndian.PutUint16(w[wramDungeon:], st.Dungeon)
	var t *[BG3ScreenSize]uint16
	if state == 0 {
		t = new([BG3ScreenSize]uint16)
		for i := range t {
			t[i] = 0x207F
		}
	} else {
		// clear the tilemap, draw the menu as it opens and choose the mode once it's down (which redraws the item
		// selected), a frame each, as the game does:
		w[wramFlashTimer] = 0
		for _, s := range [...]uint8{0, 1, 3} {
			w[wramMenuState] = s
			w[wramJoyNewH], w[wramJoyNewL] = 0, 0
			if err := e.callLong(m.itemMenu); err != nil {
				return nil, err
			}
		}
		if state == 4 || state == 10 {
			// then a frame of the menu without input, which increments the timer before it draws the circle:
			w[wramMenuState], w[wramFlashTimer] = state, st.Timer-1
			w[wramJoyNewH], w[wramJoyNewL] = 0, 0
			if err := e.callLong(m.itemMenu); err != nil {
				return nil, err
			}
		}
		t = e.vramWords(vramBG3Map2, BG3ScreenSize)
	}
	if len(m.itemMemo) >= maxItemMenus {
		clear(m.itemMemo)
	}
	m.itemMemo[k] = t
	return t, nil
}

// vramWords returns n words of VRAM from word address addr.
func (e *emu) vramWords(addr, n int) *[BG3ScreenSize]uint16 {
	t := new([BG3ScreenSize]uint16)
	for i := 0; i < n && i < len(t); i++ {
		o := (addr + i) * 2 & 0xFFFF
		t[i] = uint16(e.ppu.VRAM[o]) | uint16(e.ppu.VRAM[o+1])<<8
	}
	return t
}

// callLong runs the long routine at pc (JSL, RTL), then the NMI's updates to VRAM (DoNMIUpdates), as the next NMI
// would.
func (e *emu) callLong(pc uint32) error {
	o := e.callLongOperand - scratchBase
	e.scratch00[o], e.scratch00[o+1], e.scratch00[o+2] = byte(pc), byte(pc>>8), byte(pc>>16)
	return e.call(e.pcCallLong)
}

// emitCallLong emits the routine callLong runs: JSL to the operand it sets, then DoNMIUpdates.
func (e *emu) emitCallLong(a *asm.Emitter) {
	e.pcCallLong = a.Label("callLong")
	a.SEP(0x30)
	e.callLongOperand = a.Label("callLongJSL") + 1
	a.JSL(0)
	a.SEP(0x30)
	a.JSR_abs(uint16(e.a.doNMIUpdates))
	a.STP()
}

// callNear runs the near routine at pc (JSR, RTS) from another bank: it returns to rtl, an RTL in pc's bank, which
// returns to the caller. No NMI updates follow.
func (e *emu) callNear(pc, rtl uint32) error {
	o := e.callNearOperand - scratchBase
	e.scratch00[o], e.scratch00[o+1], e.scratch00[o+2] = byte(pc), byte(pc>>8), byte(pc>>16)
	o = e.callNearRTL - scratchBase
	r := uint16(rtl - 1)
	e.scratch00[o], e.scratch00[o+1] = byte(r), byte(r>>8)
	return e.call(e.pcCallNear)
}

// runFrom runs the ROM's code from pc, with 8-bit registers and the data bank $00, until it reaches until.
func (e *emu) runFrom(pc, until uint32) error {
	o := e.jumpLongOperand - scratchBase
	e.scratch00[o], e.scratch00[o+1], e.scratch00[o+2] = byte(pc), byte(pc>>8), byte(pc>>16)
	c := &e.sys.CPU
	c.Stopped, c.Waiting = false, false
	c.SP = 0x01FF
	c.RD = 0
	c.RDBR = 0
	e.sys.SetPC(e.pcJumpLong)
	return e.runUntil(until, maxCycles)
}

// emitCallNear emits the routines callNear and runFrom run. callNear's pushes the return address for the RTL (its
// STP), then the one for the routine's RTS (the RTL in the routine's bank, set by callNear), and jumps to the routine.
func (e *emu) emitCallNear(a *asm.Emitter) {
	e.pcCallNear = a.Label("callNear")
	a.SEP(0x30)
	a.PHK()
	ret := a.PC() + 3 + 3 + 4
	a.PEA(uint16(ret - 1))
	e.callNearRTL = a.Label("callNearRTL") + 1
	a.PEA(0)
	e.callNearOperand = a.Label("callNearJML") + 1
	a.JML(0)
	if a.PC() != ret {
		panic("underworldmap: callNear's return address")
	}
	a.STP()

	e.pcJumpLong = a.Label("jumpLong")
	a.SEP(0x30)
	e.jumpLongOperand = a.Label("jumpLongJML") + 1
	a.JML(0)
}

// TextState is how far a player's message is drawn.
type TextState struct {
	// SRAM is the player's save data from $7EF000 (their name, and the items a choice of item shows):
	SRAM []byte
	// Module is the module the text is shown in ($10); Message, MessagingModule, Render, ReadPos, Scroll, Choice,
	// TopLeft and Number are $1CF0, $1CD8, $1CD4, $1CD9, $1CDF, $1CE8, $1CD2 and $1CF2:
	Module          uint8
	Message         uint16
	MessagingModule uint8
	Render          uint8
	ReadPos         uint16
	Scroll          uint8
	Choice          uint8
	TopLeft         uint16
	Number          uint16
	// Wait2 is $1CE9 (text_wait_countdown2), the frames before a key is taken at a choice, a pause or the end:
	Wait2 uint8
	// Parent is the message the player's choice was drawn over (0 if not known or none), which a session that
	// starts at a choice draws first:
	Parent uint16
	// Alt is the randomizer's own text the message shows in place of the game's while its flag is set (see
	// AltText), nil while it isn't:
	Alt []byte
}

// TextScreen is a text box as the screen shows it: BG3's first screen with the box drawn, the box's rectangle in it
// (in tiles), and the characters' tiles ($180 on, 2bpp).
type TextScreen struct {
	Tilemap    [BG3ScreenSize]uint16
	X, Y, W, H int
	Chr        [TextChrSize]byte
}

// TextSession follows a player through a message: it runs the game's text routines a frame at a time as the player's
// game does, which draws each character as it comes, and catches up with the player's state when it's behind
// (pressing what the player must have pressed: A to go on, a direction to change the choice). Each view has its own;
// they share the menus' emulator, which holds one session's state at a time.
type TextSession struct {
	m *Menus
	// the emulator's WRAM and VRAM while another session or the item menu had it:
	wram *[0x20000]byte
	vram *[0x10000]byte
	// started is whether the message was initialized; at is the target last caught up with:
	started bool
	at      TextState
}

// NewTextSession starts following a player's messages.
func (m *Menus) NewTextSession() *TextSession { return &TextSession{m: m} }

// the most text routine frames a catch-up runs:
const maxTextSteps = 4000

// textProgress orders where a message is: the render state, then the read position and the scroll's line counter.
func textProgress(w []byte) (render uint8, pos uint16, scroll uint8) {
	return w[wramTextRender], binary.LittleEndian.Uint16(w[wramTextReadPos:]), w[wramTextScroll]
}

func textBehind(render uint8, pos uint16, scroll uint8, st *TextState) bool {
	if render != st.Render {
		return render < st.Render
	}
	if pos != st.ReadPos {
		return pos < st.ReadPos
	}
	return scroll < st.Scroll
}

// TextShown reports whether a text box is on the screen in state st: a message initialized (the messaging module
// is 1, or 2 for the save options after death) and not finished (render state 4 takes the box away). Until the
// game initializes a message, its state is the last one's.
func TextShown(st *TextState) bool {
	return st.MessagingModule != 0 && st.Render < 4
}

// Step brings the session to state st, runs frames more frames of the message after it on its own (the player
// pressing nothing, as the text goes on drawing between the player's states), and returns the text box, or nil
// while none is shown (TextShown).
func (s *TextSession) Step(st TextState, frames int) (*TextScreen, error) {
	if !TextShown(&st) {
		// the next message shown starts over:
		s.started = false
		return nil, nil
	}
	m := s.m
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.e
	if m.owner != s {
		if prev := m.owner; prev != nil {
			prev.save()
		}
		if s.wram != nil {
			e.sys.WRAM, e.ppu.VRAM = *s.wram, *s.vram
		}
		m.owner = s
	}
	w := e.sys.WRAM[:]
	// another kind of text (the module or the messaging module changed) starts over; another message is either the
	// choice made (see choose) or starts over:
	restart := !s.started || st.MessagingModule != s.at.MessagingModule || st.Module != s.at.Module ||
		!bytes.Equal(st.Alt, s.at.Alt)
	if s.started && !restart && st.Message == s.at.Message {
		// a message drawn further back than the last state is another one:
		restart = textBehind(st.Render, st.ReadPos, st.Scroll, &s.at)
	}
	if restart {
		if err := s.start(&st, true); err != nil {
			s.started = false
			return nil, err
		}
	}
	s.at = st
	s.at.Alt = bytes.Clone(st.Alt)
	if binary.LittleEndian.Uint16(w[wramTextMessage:]) != st.Message {
		if err := s.choose(&st); err != nil {
			return nil, err
		}
	}
	// catch up, holding A through the waits, and pressing it where the text stops short of the player's (a key to
	// press: the player went on). Only then, since a frame can draw several characters and reach a choice, which a
	// press would make:
	press := false
	for i := 0; i < maxTextSteps; i++ {
		render, pos, scroll := textProgress(w)
		if !textBehind(render, pos, scroll, &st) || render >= 4 {
			break
		}
		w[wramJoyHeldL] = 0x80
		w[wramJoyNewH], w[wramJoyNewL] = 0, 0
		if press {
			w[wramTextWait2] = 0
			w[wramJoyNewL] = 0x80
		}
		if err := s.frame(); err != nil {
			return nil, err
		}
		r2, p2, s2 := textProgress(w)
		press = r2 == render && p2 == pos && s2 == scroll && render == 3 && pos < st.ReadPos
	}
	// the frames before a key is taken at a choice, a pause or the end (text_wait_countdown2, which only the commands
	// waiting for a key count down: they go on only with a key), as far as the player's; once they're over, a frame
	// more, in which a choice of item draws its item in the box (as it does every frame with no key):
	counted := false
	for i := 0; i < 64 && w[wramTextRender] == 3 && w[wramTextWait2] > st.Wait2; i++ {
		w[wramJoyHeldL], w[wramJoyNewH], w[wramJoyNewL] = 0, 0, 0
		if err := s.frame(); err != nil {
			return nil, err
		}
		counted = true
	}
	if counted && w[wramTextRender] == 3 && w[wramTextWait2] == 0 {
		w[wramJoyHeldL], w[wramJoyNewH], w[wramJoyNewL] = 0, 0, 0
		if err := s.frame(); err != nil {
			return nil, err
		}
	}
	// a choice of item (the pond's "pick something to throw in": RenderText_Draw_ChooseItem), which keeps the
	// message and draws the item chosen ($1CE8) into the box: down, as the player pressed, to their item. Only the
	// choice of item changes $1CE8 with down and the message kept; anything else leaves it, which ends the presses:
	for i := 0; i < 32 && w[wramTextRender] == 3 && w[wramTextChoice] != st.Choice; i++ {
		if binary.LittleEndian.Uint16(w[wramTextMessage:]) != st.Message {
			break
		}
		was := w[wramTextChoice]
		w[wramTextWait2] = 0
		w[wramJoyHeldL], w[wramJoyNewH], w[wramJoyNewL] = 0, 0x04, 0
		if err := s.frame(); err != nil {
			return nil, err
		}
		if w[wramTextChoice] == was {
			break
		}
	}
	// then on its own:
	for i := 0; i < frames && i < maxTextSteps; i++ {
		if w[wramTextRender] >= 4 {
			break
		}
		w[wramJoyHeldL], w[wramJoyNewH], w[wramJoyNewL] = 0, 0, 0
		if err := s.frame(); err != nil {
			return nil, err
		}
	}
	return s.screen(), nil
}

// start initializes the message of st as the game does when a dialog begins. At a choice, with parent, it starts
// with the message the choice was made in and makes it (see choose).
func (s *TextSession) start(st *TextState, parent bool) error {
	if parent && st.Parent != 0 && st.Parent != st.Message {
		p := *st
		p.Message, p.Choice = st.Parent, 0
		if err := s.start(&p, false); err != nil {
			return err
		}
		return s.choose(st)
	}
	e := s.m.e
	e.restore()
	w := e.sys.WRAM[:]
	writeSave(w, st.SRAM, 0, saveDataSize)
	// the name the Name command writes is read from the cart's save slot the game loaded:
	copy(e.sys.SRAM[sramName:sramName+12], slice(st.SRAM, sramName, 12))
	binary.LittleEndian.PutUint16(e.sys.SRAM[sramSlotSelected:], 2)
	w[0x10] = st.Module
	if st.Module == 0x14 {
		// the attract mode's texts reset the HUD's palettes; it isn't drawn:
		w[0x10] = 0x0E
	}
	binary.LittleEndian.PutUint16(w[wramTextMessage:], st.Message)
	binary.LittleEndian.PutUint16(w[wramTextNumber:], st.Number)
	if m := s.m; m.altOK && st.Alt != nil {
		w[m.alt.Flag] = 1
		copy(w[m.alt.Buffer:m.alt.Buffer+AltTextSize], st.Alt)
	}
	w[wramTextModule] = st.MessagingModule
	if st.MessagingModule == 1 {
		// initialize first:
		w[wramTextModule] = 0
	}
	w[wramJoyHeldL], w[wramJoyNewH], w[wramJoyNewL] = 0, 0, 0
	if err := s.frame(); err != nil {
		return err
	}
	// the box where the player's is (by Link's place on their screen, which isn't known here):
	if st.TopLeft != 0 {
		binary.LittleEndian.PutUint16(w[wramTextTopLeft:], st.TopLeft)
	}
	s.started = true
	return nil
}

// choose changes the choice of the message drawn until it's the message of st, as the player's directions did: at a
// choice the game draws the message of the choice made (an arrow by it) over the box.
func (s *TextSession) choose(st *TextState) error {
	w := s.m.e.sys.WRAM[:]
	// draw on to the choice, holding A through the waits but pressing nothing:
	last := -1
	for i, still := 0, 0; i < maxTextSteps && still < 64; i++ {
		render, pos, scroll := textProgress(w)
		if render >= 4 {
			break
		}
		if p := int(render)<<24 | int(pos)<<8 | int(scroll); p == last {
			still++
		} else {
			last, still = p, 0
		}
		w[wramJoyHeldL], w[wramJoyNewH], w[wramJoyNewL] = 0x80, 0, 0
		if err := s.frame(); err != nil {
			return err
		}
	}
	for i := 0; i < 8 && binary.LittleEndian.Uint16(w[wramTextMessage:]) != st.Message; i++ {
		// down ($04) or up ($08) toward the choice; with the choice already made, both in turn:
		dir := uint8(0x04)
		switch c := w[wramTextChoice]; {
		case c > st.Choice:
			dir = 0x08
		case c == st.Choice && i%2 == 1:
			dir = 0x08
		}
		w[wramTextWait2] = 0
		w[wramJoyHeldL], w[wramJoyNewH], w[wramJoyNewL] = 0, dir, 0
		if err := s.frame(); err != nil {
			return err
		}
	}
	if binary.LittleEndian.Uint16(w[wramTextMessage:]) != st.Message {
		// not a choice the session could make; the message itself, as it's drawn now:
		return s.start(st, false)
	}
	return nil
}

// frame runs a frame of the text: RenderText, then the NMI's uploads.
func (s *TextSession) frame() error {
	e := s.m.e
	if err := e.callLong(s.m.renderText); err != nil {
		return fmt.Errorf("underworldmap: RenderText: %w", err)
	}
	return nil
}

// save keeps the emulator's state for the session while another uses it.
func (s *TextSession) save() {
	e := s.m.e
	if s.wram == nil {
		s.wram, s.vram = new([0x20000]byte), new([0x10000]byte)
	}
	*s.wram, *s.vram = e.sys.WRAM, e.ppu.VRAM
}

// Close lets the session's state go.
func (s *TextSession) Close() {
	m := s.m
	m.mu.Lock()
	if m.owner == s {
		m.owner = nil
	}
	m.mu.Unlock()
	s.wram, s.vram, s.started = nil, nil, false
}

// screen returns the text box as the emulator's VRAM has it.
func (s *TextSession) screen() *TextScreen {
	e := s.m.e
	ts := &TextScreen{Tilemap: *e.vramWords(vramBG3Map, BG3ScreenSize)}
	for i := range ts.Chr {
		ts.Chr[i] = e.ppu.VRAM[(vramTextChr*2+i)&0xFFFF]
	}
	tl := int(binary.LittleEndian.Uint16(e.sys.WRAM[wramTextTopLeft:])) - vramBG3Map
	ts.X, ts.Y, ts.W, ts.H = tl&0x1F, tl>>5&0x1F, 24, 8
	if ts.X+ts.W > 32 {
		ts.W = 32 - ts.X
	}
	if ts.Y+ts.H > 32 {
		ts.H = 32 - ts.Y
	}
	return ts
}
