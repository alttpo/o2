package alttp

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"time"

	"o2/games/alttp/underworldmap"
	"o2/snes"

	"github.com/alttpo/snes/mapping/lorom"
)

// The item menu, dialogs and the file select, for the Spectate views
//
// A view draws a watched player's item menu, text boxes and file select screens with the game's own routines, run in
// an emulator of the view's (underworldmap.Menus), from a few bytes of the player's WRAM rather than from their
// screen. Those bytes are read only while someone watches the player (fullOAMWanted) and the player is in a menu,
// and sent in MsgMenuState to the watchers alone, as the whole OAM table is (see fulloam.go):
//
//   - the item menu ($0E $01): its state, the item selected, the bottle menu's row and the flashing circle's timer
//     ($0200-$0207) and the dungeon ($040C), whose items it shows. The timer counts frames, so it's sent with the
//     others when they change, and views count it on from there;
//   - text ($0E $02, the save menu $0E $0B, choosing where to start $1B, the save options after death $12): the text
//     state $1CD0-$1CF4, as soon as the message, its window, the messaging module, the render state or the choice
//     change, and how far it's drawn (the read position and the scroll's counter) at most every menuTextEvery frames,
//     since views draw the text on by themselves between; and in a randomizer's ROM its own text, which the message
//     shows in place of the game's while its flag is set (underworldmap.AltText: the dungeon item notices and the
//     like), the flag and the text up to its end ($7F) in menuSpaceAltText, sent with the rest when either changes;
//     and the player's name from the save data ($7EF3D9) in menuSpaceSave, which messages show (choosing where to
//     start) and isn't in the save data o2 sends the group;
//   - the file select ($01-$04): the cursors ($C8-$CD, in the main WRAM read already), the name being entered
//     ($0B10-$0B16, $0630, and the slot it's for, $0200), and the save files' names, hearts, swords, shields, armor
//     and deaths from the cart's SRAM.
//
// MsgMenuState: `space u8 (0 WRAM, 1 the cart's SRAM, 2 o2's, 3 a randomizer's text, 4 the save data from $7EF000),
// n u8, n × (offset u16, length u8, bytes)`. alttpo never watches, so never receives it.

// menuSpan is a span of WRAM or SRAM that MsgMenuState carries.
type menuSpan struct {
	offs uint16
	n    uint8
}

var (
	menuItemSpans = []menuSpan{{0x0200, 8}, {0x040C, 2}}
	menuTextSpan  = menuSpan{0x1CD0, 0x25}
	// the module, in the modules that aren't synced, where no location is sent (the title, the file select,
	// loading, the attract mode, choosing where to start):
	menuModuleSpans = []menuSpan{{0x0010, 2}, {0x00B0, 1}}
	// the file select's cursors and the name entry's:
	menuFileSelectSpans = []menuSpan{{0x00C8, 6}, {0x0B10, 7}, {0x0630, 2}, {0x0200, 2}}
	// a save file's parts the file select shows, offsets in a slot of the cart's SRAM: the equipment ($340-$38F:
	// sword, shield and armor, the hearts, and the items, rupees, bombs, arrows, pendants, crystals and what
	// z3randomizer's file select tracks, which it shows), the name and the slot's mark ($3D9-$3E6, the mark at $3E1
	// in the JP version, $3E5 in the US), the deaths ($401 in the JP version, $405 in the US) and z3randomizer's
	// count it shows ($470):
	menuSaveFileSpans = []menuSpan{{0x340, 0x50}, {0x3D9, 14}, {0x401, 6}, {0x470, 1}}
	// z3randomizer's file name (ExtendedFileNameSRAM, 12 words), where the second slot starts in the vanilla game:
	menuSaveFileName = menuSpan{0x500, 24}
	// the player's name in the save data ($7EF3D9; 6 words, 4 in the JP version), which text shows:
	menuSaveName = menuSpan{0x3D9, 12}
)

const (
	menuSpaceWRAM = 0
	menuSpaceSRAM = 1
	// menuSpaceO2 are values o2 keeps rather than the game: offset 0, the message a choice was made in (see
	// menuTextParent):
	menuSpaceO2 = 2
	// menuSpaceAltText is a randomizer's own text (see underworldmap.AltText): offset 0 its flag, then its buffer:
	menuSpaceAltText = 3
	// menuSpaceSave is the save data from $7EF000 (the player's name; menuSaveName):
	menuSpaceSave = 4
	saveDataSize  = 0x500
	// the save slots, 0x500 bytes each from the cart's SRAM at $700000:
	saveSlots    = 3
	saveSlotSize = 0x500
	// menuTextEvery is how often the text's progress alone is sent, in frames:
	menuTextEvery = 4
	// menuRefresh is how often an unchanged menu state is sent again, in frames; menuSaveFilesRefresh the files':
	menuRefresh          = 60
	menuSaveFilesRefresh = 240
	// menuSaveFilesReadEvery is how often the save files are read in the file select, in WRAM read cycles:
	menuSaveFilesReadEvery = 8
)

// menuWRAMSize covers the WRAM spans above; menuSRAMSize the save slots:
const (
	menuWRAMSize = 0x2000
	menuSRAMSize = saveSlots * saveSlotSize
)

// menuRemote is a player's menu state as their MsgMenuState messages had it.
type menuRemote struct {
	wram [menuWRAMSize]byte
	sram [menuSRAMSize]byte
	o2   [2]byte
	alt  [1 + underworldmap.AltTextSize]byte
	save [saveDataSize]byte
	// when each kind last arrived (zero: never):
	itemAt, textAt, fileSelectAt, saveFilesAt, nameAt time.Time
}

// menuState is what the local player last sent of it.
type menuState struct {
	item, fileSelect, saveFiles, module changeSender
	// unsyncedFrame is the frame counter ($1A) sendUnsynced last sent at:
	unsyncedFrame   uint8
	unsyncedFrameOK bool
	// textControl is the text's state but its progress, as last sent, textFull all of it, and textAge the frames
	// since it was:
	textControl    uint64
	textFull       uint64
	textControlOK  bool
	textAge        int
	saveFilesFrame int
	// sram is the save files' parts as last read:
	sram      [menuSRAMSize]byte
	sramFresh bool
	// audience is who it last went to: the watchers' count, and +1 for a view of the local player's own:
	audience int
	// o2 are the values of menuSpaceO2; textRender is the text's render state last read:
	o2         [2]byte
	textRender uint8
}

// menuTextParent keeps the message a choice is made in: the message the text shows when it's first drawn (its
// render state reaching 3), which a choice then replaces with the message of the choice made (an arrow by it), drawn
// over the box. Views that start following the text at a choice draw that message first.
func (st *menuState) menuTextParent(t []byte) {
	render, msg := t[0x04], binary.LittleEndian.Uint16(t[0x20:])
	if t[0x08] == 0 {
		// not initialized yet:
		render = 0
	}
	if render == 3 && st.textRender != 3 {
		binary.LittleEndian.PutUint16(st.o2[:], msg)
	}
	st.textRender = render
}

// menuInItemMenu, menuInText and menuInFileSelect tell which menu module m, submodule sub is in.
func menuInItemMenu(m Module, sub uint8) bool { return m == 0x0E && sub == 0x01 }

func menuInText(m Module, sub uint8) bool {
	switch m {
	case 0x0E:
		return sub == 0x02 || sub == 0x0B
	case 0x1B:
		return true
	case 0x12:
		return sub >= 0x08
	}
	return false
}

func menuInFileSelect(m Module) bool { return m >= 0x01 && m <= 0x04 }

// menuStateWanted reports whether the local player's menu state is to be read and sent: while someone watches.
func (g *Game) menuStateWanted() bool {
	return g.fullOAMWanted() && g.ROMVerified
}

// enqueueMenuReads adds the reads of the menu the local player is in, while someone watches them, on the read
// cycles that read WRAM (which also come round in the modules that aren't synced, unlike those that read SRAM): its
// WRAM, and in the file select the save files every menuSaveFilesReadEvery cycles.
func (g *Game) enqueueMenuReads(q []snes.Read) []snes.Read {
	if !g.menuStateWanted() {
		return q
	}
	m, sub := Module(g.wram[0x10]), g.wram[0x11]
	switch {
	case menuInItemMenu(m, sub):
		for _, s := range menuItemSpans {
			q = g.readEnqueue(q, 0xF50000|uint32(s.offs), int(s.n), nil)
		}
	case menuInText(m, sub):
		q = g.readEnqueue(q, 0xF50000|uint32(menuTextSpan.offs), int(menuTextSpan.n), nil)
		if g.altTextOK {
			q = g.readEnqueue(q, 0xF50000+g.altText.Flag, 1, nil)
			for o := uint32(0); o < underworldmap.AltTextSize; o += 0x80 {
				q = g.readEnqueue(q, 0xF50000+g.altText.Buffer+o, 0x80, nil)
			}
		}
	case menuInFileSelect(m):
		// (the cursors are in the main read):
		for _, s := range menuFileSelectSpans[1:] {
			q = g.readEnqueue(q, 0xF50000|uint32(s.offs), int(s.n), nil)
		}
		st := &g.menuState
		if st.saveFilesFrame--; st.saveFilesFrame <= 0 {
			st.saveFilesFrame = menuSaveFilesReadEvery
			for _, s := range menuSaveFileSpansAll {
				q = g.readEnqueue(q, menuSaveSlotPak(0, s.offs), int(s.n), nil)
			}
		}
	default:
		g.menuState.saveFilesFrame = 0
	}
	return q
}

// menuAltText returns the randomizer's own text as menuSpaceAltText has it, and its spans: its flag, and while it's
// set the text up to its end ($7F); nil without one.
func (g *Game) menuAltText() (mem []byte, spans []menuSpan) {
	if !g.altTextOK {
		return nil, nil
	}
	mem = []byte{g.wram[g.altText.Flag]}
	spans = []menuSpan{{0, 1}}
	if mem[0] == 0 {
		return
	}
	buf := g.wram[g.altText.Buffer : g.altText.Buffer+underworldmap.AltTextSize]
	if n := bytes.IndexByte(buf, 0x7F); n >= 0 {
		buf = buf[:n+1]
	}
	mem = append(mem, buf...)
	for o := 1; o < len(mem); o += 0x80 {
		spans = append(spans, menuSpan{uint16(o), uint8(min(0x80, len(mem)-o))})
	}
	return
}

// menuSaveSlotPak is the FX Pak Pro address of offs in save slot k of the cart's SRAM ($700000 on).
func menuSaveSlotPak(k int, offs uint16) uint32 {
	pak, err := lorom.BusAddressToPak(0x700000 + uint32(k)*saveSlotSize + uint32(offs))
	if err != nil {
		panic(err)
	}
	return pak
}

// readMenuResponse keeps a save file's part from an SRAM read response, found by its address.
func (g *Game) readMenuResponse(rsp snes.Response) {
	o := int(rsp.Address) - int(menuSaveSlotPak(0, 0))
	if o < 0 || o+len(rsp.Data) > menuSRAMSize {
		return
	}
	st := &g.menuState
	copy(st.sram[o:], rsp.Data)
	st.sramFresh = true
}

// appendMenuSpans appends spans of mem to b, as MsgMenuState has them.
func appendMenuSpans(b []byte, mem []byte, spans []menuSpan) []byte {
	for _, s := range spans {
		b = binary.LittleEndian.AppendUint16(b, s.offs)
		b = append(b, s.n)
		b = append(b, mem[s.offs:int(s.offs)+int(s.n)]...)
	}
	return b
}

// SerializeMenuState writes MsgMenuState: spans of space (menuSpaceWRAM or menuSpaceSRAM) from mem.
func SerializeMenuState(w io.Writer, space uint8, mem []byte, spans []menuSpan) error {
	b := []byte{byte(MsgMenuState), space, uint8(len(spans))}
	b = appendMenuSpans(b, mem, spans)
	_, err := w.Write(b)
	return err
}

// menuSaveFileSpansAll are the save files' parts of every slot, offsets into the cart's SRAM:
var menuSaveFileSpansAll = func() (spans []menuSpan) {
	for k := 0; k < saveSlots; k++ {
		for _, s := range menuSaveFileSpans {
			spans = append(spans, menuSpan{uint16(k*saveSlotSize) + s.offs, s.n})
		}
	}
	return append(spans, menuSaveFileName)
}()

// sendMenuState sends the menu state of the local player to the clients watching it, and gives it to a view of its
// own, when it changed. Called from sendPackets once per frame, in any module.
func (g *Game) sendMenuState() {
	remote, self := g.watchedRemotely(), g.spectatesSelf()
	st := &g.menuState
	if !remote && !self || !g.ROMVerified {
		st.audience = 0
		return
	}
	// someone new watching gets it all at once:
	audience := g.net.watchers
	if self {
		audience++
	}
	if audience > st.audience {
		st.item, st.fileSelect, st.saveFiles, st.module = changeSender{}, changeSender{}, changeSender{}, changeSender{}
		st.textControlOK = false
	}
	st.audience = audience
	local := g.local
	m := g.makeBroadcastMessage()
	add := func(cs *changeSender, every int, space uint8, mem []byte, spans []menuSpan) {
		g.addOnChange(m, cs, every, func(w io.Writer) error {
			return SerializeMenuState(w, space, mem, spans)
		})
	}
	if _, synced := modulesOKForSync[uint8(local.Module)]; !synced {
		add(&st.module, menuRefresh, menuSpaceWRAM, g.wram[:], menuModuleSpans)
	}
	switch {
	case menuInItemMenu(local.Module, local.SubModule):
		// all but the flashing circle's timer ($0207), which views count on, decide whether it changed:
		var key [10]byte
		copy(key[:], g.wram[0x0200:0x0207])
		copy(key[8:], g.wram[0x040C:0x040E])
		if g.changeDue(&st.item, hash64(key[:]), menuRefresh) {
			_ = m.add(func(w io.Writer) error { return SerializeMenuState(w, menuSpaceWRAM, g.wram[:], menuItemSpans) })
		}
	case menuInText(local.Module, local.SubModule):
		t := g.wram[menuTextSpan.offs : menuTextSpan.offs+uint16(menuTextSpan.n)]
		// all but how far it's drawn ($1CD9-$1CDA, $1CDF) and the timers ($1CE0-$1CE1, $1CE9):
		var key [0x25]byte
		copy(key[:], t)
		for _, o := range []int{0x09, 0x0A, 0x0F, 0x10, 0x11, 0x19} {
			key[o] = 0
		}
		st.menuTextParent(t)
		copy(key[0x23:], st.o2[:])
		alt, altSpans := g.menuAltText()
		name := g.wram[0xF000+uint32(menuSaveName.offs) : 0xF000+uint32(menuSaveName.offs)+uint32(menuSaveName.n)]
		h, full := hash64(append(append(key[:], alt...), name...)), hash64(t)
		st.textAge++
		if !st.textControlOK || st.textControl != h || full != st.textFull && st.textAge >= menuTextEvery ||
			st.textAge >= menuRefresh {
			_ = m.add(func(w io.Writer) error {
				return SerializeMenuState(w, menuSpaceWRAM, g.wram[:], []menuSpan{menuTextSpan})
			})
			_ = m.add(func(w io.Writer) error {
				return SerializeMenuState(w, menuSpaceO2, st.o2[:], []menuSpan{{0, 2}})
			})
			if alt != nil {
				_ = m.add(func(w io.Writer) error {
					return SerializeMenuState(w, menuSpaceAltText, alt, altSpans)
				})
			}
			_ = m.add(func(w io.Writer) error {
				return SerializeMenuState(w, menuSpaceSave, g.wram[0xF000:0xF000+saveDataSize], []menuSpan{menuSaveName})
			})
			st.textControl, st.textFull, st.textControlOK, st.textAge = h, full, true, 0
		}
	case menuInFileSelect(local.Module):
		add(&st.fileSelect, menuRefresh, menuSpaceWRAM, g.wram[:], menuFileSelectSpans)
		if st.sramFresh {
			add(&st.saveFiles, menuSaveFilesRefresh, menuSpaceSRAM, st.sram[:], menuSaveFileSpansAll)
		}
	default:
		st.textControlOK, st.textRender, st.o2 = false, 0, [2]byte{}
	}
	if m.Len() <= 1 {
		return
	}
	if remote {
		g.sendWatchers(m.Bytes(), m.segs)
	}
	if self {
		g.spectateSelfSent(nil, m.Bytes())
	}
}

// sendUnsynced sends what views show of the local player in a module that isn't synced, where nothing else is sent
// (see sendPackets): its module and menu state, to the players watching it and its own views, once a game frame.
// Called on every read of the SNES in those modules.
func (g *Game) sendUnsynced() {
	st := &g.menuState
	if f := g.wram[0x1A]; st.unsyncedFrameOK && f == st.unsyncedFrame {
		return
	} else {
		st.unsyncedFrame, st.unsyncedFrameOK = f, true
		// the frame number the packets carry (see makeBroadcastMessage), which the synced path in readMainComplete
		// otherwise keeps; left stale here, every packet sent from a menu would carry the frame it was entered on:
		g.lastGameFrame = f
	}
	if g.spectating() || g.local.Index() < 0 && !g.spectatesSelf() || g.IsResetting() {
		return
	}
	if g.spectatesSelf() {
		g.spectateSelfPlayer()
	}
	g.sendMenuState()
	g.spectateSelfFlush()
}

// DeserializeMenuState reads MsgMenuState into p.Menu.
func (g *Game) DeserializeMenuState(p *Player, r io.Reader) (err error) {
	var hdr [2]byte
	if _, err = io.ReadFull(r, hdr[:]); err != nil {
		return fmt.Errorf("error deserializing menu state: %w", err)
	}
	space, n := hdr[0], int(hdr[1])
	if p.Menu == nil {
		p.Menu = &menuRemote{}
	}
	var mem []byte
	switch space {
	case menuSpaceWRAM:
		mem = p.Menu.wram[:]
	case menuSpaceSRAM:
		mem = p.Menu.sram[:]
	case menuSpaceO2:
		mem = p.Menu.o2[:]
	case menuSpaceAltText:
		mem = p.Menu.alt[:]
	case menuSpaceSave:
		mem = p.Menu.save[:]
	default:
		return fmt.Errorf("error deserializing menu state: space %d", space)
	}
	now := time.Now()
	for i := 0; i < n; i++ {
		var sh [3]byte
		if _, err = io.ReadFull(r, sh[:]); err != nil {
			return fmt.Errorf("error deserializing menu state: %w", err)
		}
		offs, l := int(binary.LittleEndian.Uint16(sh[:])), int(sh[2])
		if offs+l > len(mem) {
			return fmt.Errorf("error deserializing menu state: span $%04x+%d", offs, l)
		}
		if _, err = io.ReadFull(r, mem[offs:offs+l]); err != nil {
			return fmt.Errorf("error deserializing menu state: %w", err)
		}
		if space == menuSpaceSRAM {
			p.Menu.saveFilesAt = now
			continue
		}
		if space == menuSpaceSave {
			p.Menu.nameAt = now
			continue
		}
		if space == menuSpaceO2 || space == menuSpaceAltText {
			continue
		}
		switch {
		case offs == 0x0010 && l == 2:
			// the module of an unsynced one (the file select, the title...), which no location tells:
			if _, synced := modulesOKForSync[mem[0x10]]; !synced {
				p.Module, p.SubModule = Module(mem[0x10]), mem[0x11]
			}
		case offs == 0x00B0 && l == 1:
			if _, synced := modulesOKForSync[uint8(p.Module)]; !synced {
				p.SubSubModule = mem[0xB0]
			}
		case offs == int(menuTextSpan.offs):
			p.Menu.textAt = now
		case offs == 0x0200 && l == 8:
			p.Menu.itemAt = now
		case offs == 0x00C8:
			p.Menu.fileSelectAt = now
		}
	}
	return nil
}
