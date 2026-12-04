package underworldmap

import (
	"encoding/binary"
	"errors"
)

// The HUD, as the game builds it: RebuildHUD copies the HUD's template into the tilemap buffer at $7EC700 and fills it
// in from the save data (UpdateHUDBuffer: the item selected, the magic meter, rupees, bombs, arrows, keys and hearts),
// and NMI uploads the buffer's 165 words to BG3's tilemap at word $6040. Running the ROM's own routine draws the HUD of
// the ROM the players run: the randomizers built on z3randomizer replace much of it (newhud.asm: rupees of 4 digits,
// the goal's counter, the dungeon's item counts, their own icons), which a copy of the vanilla routine can't show.

// HUDWords is the size of the HUD's tilemap buffer in words, which NMI uploads to BG3's third row on:
const HUDWords = 165

// WRAM the HUD's routines read and write:
const (
	wramHUDBuffer = 0xC700 // the HUD's tilemap buffer ($7EC700)
	wramIndoors   = 0x001B // in the underworld
	// wramUpdateHUDFlag is z3randomizer's UpdateHUDFlag ($7EBE00): its HUD only draws the goal's and the dungeon's
	// counters in a frame that sets it, which the game does when they change; set for every HUD drawn here.
	wramUpdateHUDFlag = 0xBE00
)

// HUDState is what the HUD is drawn from.
type HUDState struct {
	// SRAM is the player's save data from $7EF000:
	SRAM []byte
	// Item is the item selected ($0202), Dungeon the dungeon ($040C, $FF outside) and Indoors whether the player is
	// in the underworld ($1B):
	Item    uint8
	Dungeon uint16
	Indoors bool
}

type hudKey struct {
	sram    uint64
	item    uint8
	dungeon uint16
	indoors bool
}

// maxHUDs is the most HUDs kept drawn:
const maxHUDs = 256

// findRebuildHUD finds RebuildHUD's long entry, `PHB : PHK : PLB : JSR RebuildHUD : PLB : RTL`, where RebuildHUD is
// `REP #$30 : PHB : LDA.w #$0149 : LDX.w #template : LDY.w #$C700 : MVN $7E, bank`: at $0D:FA58 in US 1.0, $0D:FA78 in
// JP 1.0 and the randomizers (which change the template's address).
func findRebuildHUD(rom []byte) (uint32, bool) {
	sig := []byte{0xC2, 0x30, 0x8B, 0xA9, 0x49, 0x01, 0xA2}
	for i := 0; i+16 <= len(rom); i++ {
		b := rom[i:]
		match := true
		for k, v := range sig {
			if b[k] != v {
				match = false
				break
			}
		}
		if !match || b[9] != 0xA0 || b[10] != 0x00 || b[11] != 0xC7 || b[12] != 0x54 || b[13] != 0x7E {
			continue
		}
		rebuild := uint32(i&0x7FFF | 0x8000)
		bank := i &^ 0x7FFF
		for j := bank; j+8 <= bank+0x8000 && j+8 <= len(rom); j++ {
			c := rom[j:]
			if c[0] == 0x8B && c[1] == 0x4B && c[2] == 0xAB && c[3] == 0x20 && uint32(c[4])|uint32(c[5])<<8 == rebuild &&
				c[6] == 0xAB && c[7] == 0x6B {
				return uint32(j>>15)<<16 | uint32(j&0x7FFF|0x8000), true
			}
		}
		return 0, false
	}
	return 0, false
}

// findRebuildHUDUpdate finds RebuildHUD_update, the routine after RebuildHUD that updates the HUD's buffer without
// copying the template into it first (`REP #$30 : PHB : PHK : PLB : JSR UpdateHUDBuffer`, after RebuildHUD's `BRA`),
// from RebuildHUD's long entry at long, and the RTL of that entry, through which callNear returns from it.
// z3randomizer calls it in place of RebuildHUD where the game rebuilds the HUD as a screen loads, so its HUD keeps
// what it drew before: outdoors, where its item counter isn't drawn (NewHUD_DrawDungeonCounters skips it with the
// compass or map counters on), the counter the HUD last drew indoors.
func findRebuildHUDUpdate(rom []byte, long uint32) (update, rtl uint32, ok bool) {
	lo := romOffset(long)
	if int(lo)+8 > len(rom) {
		return 0, 0, false
	}
	rebuild := long&0xFF_0000 | uint32(rom[lo+4]) | uint32(rom[lo+5])<<8
	o := romOffset(rebuild)
	if int(o)+0x1B > len(rom) || rom[o+0x13] != 0x80 {
		return 0, 0, false
	}
	b := rom[o+0x15:]
	if b[0] != 0xC2 || b[1] != 0x30 || b[2] != 0x8B || b[3] != 0x4B || b[4] != 0xAB || b[5] != 0x20 {
		return 0, 0, false
	}
	return rebuild + 0x15, long + 7, true
}

// findItemCountInit finds where z3randomizer's Init_PostRAMClear keeps the digits of the item counter's total in WRAM
// (TotalItemCountTiles, $7ECF00), which its HUD draws after the slash: `LDA.b #$7E : PHA : PLB : REP #$30 : LDA.l
// TotalItemCount : JSL HUDHex4Digit_Long : SEP #$20` and four `LDA.b $04+n : TAX : STX.w TotalItemCountTiles+2n`, to
// the `SEP #$10` after them. The menus' emulator runs it once, as the game does when it starts.
func findItemCountInit(rom []byte) (start, end uint32, ok bool) {
	head := []byte{0xA9, 0x7E, 0x48, 0xAB, 0xC2, 0x30, 0xAF}
	for i := 0; i+40 <= len(rom); i++ {
		b := rom[i:]
		match := true
		for k, v := range head {
			if b[k] != v {
				match = false
				break
			}
		}
		if !match || b[10] != 0x22 || b[14] != 0xE2 || b[15] != 0x20 {
			continue
		}
		for n := 0; n < 4; n++ {
			c := b[16+6*n:]
			if c[0] != 0xA5 || c[1] != byte(4+n) || c[2] != 0xAA || c[3] != 0x8E {
				match = false
			}
		}
		if !match || b[40] != 0xE2 || b[41] != 0x10 {
			continue
		}
		addr := uint32(i>>15)<<16 | uint32(i&0x7FFF|0x8000)
		return addr, addr + 40, true
	}
	return 0, 0, false
}

// HUD returns the HUD's tilemap buffer as the game builds it in state st.
func (m *Menus) HUD(st HUDState) (*[HUDWords]uint16, error) {
	if !m.rebuildHUDOK {
		return nil, errors.New("underworldmap: no RebuildHUD in the ROM")
	}
	k := hudKey{sram: hashBytes(slice(st.SRAM, 0, saveDataSize)), item: st.Item, dungeon: st.Dungeon, indoors: st.Indoors}
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.hudMemo[k]; ok {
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
	if m.rebuildHUDUpdateOK {
		// the HUD as the game last rebuilt it, indoors outside a dungeon (Link's house as a game starts), then
		// updated where the player is:
		binary.LittleEndian.PutUint16(w[wramDungeon:], 0xFF)
		w[wramIndoors] = 1
		w[wramUpdateHUDFlag], w[wramUpdateHUDFlag+1] = 1, 0
		if err := e.callLong(m.rebuildHUD); err != nil {
			return nil, err
		}
	}
	binary.LittleEndian.PutUint16(w[wramDungeon:], st.Dungeon)
	w[wramIndoors] = 0
	if st.Indoors {
		w[wramIndoors] = 1
	}
	w[wramUpdateHUDFlag], w[wramUpdateHUDFlag+1] = 1, 0
	if m.rebuildHUDUpdateOK {
		if err := e.callNear(m.rebuildHUDUpdate, m.rebuildHUDRTL); err != nil {
			return nil, err
		}
	} else if err := e.callLong(m.rebuildHUD); err != nil {
		return nil, err
	}
	t := new([HUDWords]uint16)
	for i := range t {
		t[i] = binary.LittleEndian.Uint16(w[wramHUDBuffer+2*i:])
	}
	if len(m.hudMemo) >= maxHUDs {
		clear(m.hudMemo)
	}
	m.hudMemo[k] = t
	return t, nil
}
