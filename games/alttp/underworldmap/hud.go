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
	binary.LittleEndian.PutUint16(w[wramDungeon:], st.Dungeon)
	w[wramIndoors] = 0
	if st.Indoors {
		w[wramIndoors] = 1
	}
	w[wramUpdateHUDFlag], w[wramUpdateHUDFlag+1] = 1, 0
	if err := e.callLong(m.rebuildHUD); err != nil {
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
