package underworldmap

import (
	"bytes"
	"errors"
	"fmt"
)

// Standing items' graphics slots (z3randomizer's keydrop/dynamic_si_vram.asm, in the door and overworld randomizers)
//
// Those randomizers draw an item standing on the floor (a heart piece's, a boss heart's, a pot's or an enemy's drop,
// a bonk item) with chrs of their own: RequestStandingItemVRAMSlot picks a slot for the item's graphics, records the
// item in DynamicDropGFXSlots ($7E07F1, one byte per slot, 0 for none) and has the NMI upload the item's 2x2 chrs to
// the slot's VRAM address, which FreeUWGraphics (in the underworld) or FreeOWGraphics (in an area) lists: chrs of the
// common sprite sheets the room or area doesn't use (a water warp's, a heart piece's...). The chrs come from
// StandingItemGraphicsOffsets: an offset into ItemReceiptGraphicsROM, or with bit 15 an address in
// BigDecompressionBuffer ($7F8000), which DecompressAllItemGraphics builds from the ROM's sheets as the game starts.
// The top row is at the source, the bottom row $200 bytes on.

// DropSlotsWRAM is DynamicDropGFXSlots, and DropSlotsMax the most slots it has:
const (
	DropSlotsWRAM = 0x07F1
	DropSlotsMax  = 15
)

// DropGfxTables are where a ROM keeps its standing items' graphics slots (FindDropGfxTables).
type DropGfxTables struct {
	// Offsets is StandingItemGraphicsOffsets, by item; ROMBase is ItemReceiptGraphicsROM:
	Offsets, ROMBase uint32
	// UW and OW are FreeUWGraphics and FreeOWGraphics, with UWCount and OWCount slots:
	UW, OW           uint32
	UWCount, OWCount int
	// Decompress is DecompressAllItemGraphics:
	Decompress uint32
}

// dropSlotsSig is the end of RequestStandingItemVRAMSlot: `LDA.l StandingItemGraphicsOffsets,X : LDX.w ItemStackPtr :
// STA.l ItemGFXStack,X : LDA.w DynamicDropGFXIndex : AND.w #$000F : ASL : TAX : LDA.b IndoorsFlag : AND.w #$00FF :
// BEQ + : LDA.l FreeUWGraphics,X : BRA ++ : + LDA.l FreeOWGraphics,X`; -1 is any byte:
var dropSlotsSig = []int{
	0xBF, -1, -1, -1, 0xAE, -1, -1, 0x9F, -1, -1, -1,
	0xAD, 0xF0, 0x07, 0x29, 0x0F, 0x00, 0x0A, 0xAA, 0xA5, 0x1B, 0x29, 0xFF, 0x00, 0xF0, 0x06,
	0xBF, -1, -1, -1, 0x80, 0x04, 0xBF, -1, -1, -1,
}

// fixedGfxSig is DrawPotItem's `LDA.b Scrap06 : LSR : BCC + : LDA.w FixedItemGraphics,Y : BRA .setVRAM : + LDA.w
// FixedItemGraphics_thin,Y`; FixedItemGraphics follows FreeOWGraphics:
var fixedGfxSig = []int{0xA5, 0x06, 0x4A, 0x90, 0x05, 0xB9, -1, -1, 0x80, 0x03, 0xB9, -1, -1}

// receiptROMSig is TransferItemToVRAM's `ADC.w #ItemReceiptGraphicsROM : LDX.b #ItemReceiptGraphicsROM>>16 : (.set_address)
// STA.w $4302`:
var receiptROMSig = []int{0x69, -1, -1, 0xA2, -1, 0x8D, 0x02, 0x43}

// decompressAllSig is the start of DecompressAllItemGraphics: `PHP : PHB : PHD : REP #$38 : TSX : LDA.w #$1400 : TCS
// : PHX : LDA.w #$1200 : TCD`:
var decompressAllSig = []int{0x08, 0x8B, 0x0B, 0xC2, 0x38, 0xBA, 0xA9, 0x00, 0x14, 0x1B, 0xDA, 0xA9, 0x00, 0x12, 0x5B}

// findSig returns the ROM offsets where sig is.
func findSig(rom []byte, sig []int) (at []int) {
	first := byte(sig[0])
	for i := 0; i+len(sig) <= len(rom); {
		k := bytes.IndexByte(rom[i:len(rom)-len(sig)+1], first)
		if k < 0 {
			break
		}
		i += k
		ok := true
		for j, b := range sig {
			if b >= 0 && rom[i+j] != byte(b) {
				ok = false
				break
			}
		}
		if ok {
			at = append(at, i)
		}
		i++
	}
	return
}

// busOf returns the LoROM bus address of ROM offset o, in the FastROM banks.
func busOf(o int) uint32 { return uint32(o>>15|0x80)<<16 | 0x8000 | uint32(o&0x7FFF) }

func long(b []byte) uint32 { return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 }

// FindDropGfxTables finds a ROM's standing items' graphics slots; false for a ROM without them (vanilla, and
// randomizers that draw standing items otherwise).
func FindDropGfxTables(rom []byte) (t DropGfxTables, ok bool) {
	slots := findSig(rom, dropSlotsSig)
	fixed := findSig(rom, fixedGfxSig)
	receipt := findSig(rom, receiptROMSig)
	decomp := findSig(rom, decompressAllSig)
	if len(slots) != 1 || len(fixed) != 1 || len(receipt) != 1 || len(decomp) != 1 {
		return t, false
	}
	s := rom[slots[0]:]
	t.Offsets, t.UW, t.OW = long(s[1:]), long(s[27:]), long(s[33:])
	f := rom[fixed[0]:]
	end := t.OW&0xFF0000 | uint32(f[6]) | uint32(f[7])<<8
	r := rom[receipt[0]:]
	t.ROMBase = uint32(r[4])<<16 | uint32(r[1]) | uint32(r[2])<<8
	t.Decompress = busOf(decomp[0])
	if t.UW&0xFF0000 != t.OW&0xFF0000 || t.OW <= t.UW || end <= t.OW {
		return t, false
	}
	t.UWCount, t.OWCount = int(t.OW-t.UW)/2, int(end-t.OW)/2
	if t.UWCount > DropSlotsMax || t.OWCount > DropSlotsMax {
		return t, false
	}
	return t, true
}

// DropGfx draws the standing items' slots and the shops' items of a ROM that has them.
type DropGfx struct {
	t   DropGfxTables
	rom []byte
	// big is WRAM bank $7F as DecompressAllItemGraphics leaves it:
	big []byte
}

// NewDropGfx finds rom's standing items' graphics slots, or its shops' item graphics (ShopGfxTables) without them, and
// builds BigDecompressionBuffer by running DecompressAllItemGraphics.
func NewDropGfx(rom []byte) (*DropGfx, error) {
	t, ok := FindDropGfxTables(rom)
	if !ok {
		var s ShopGfxTables
		if s, ok = FindShopGfxTables(rom); ok {
			// no slots (UWCount and OWCount 0): only the shops' items, which have their sources already:
			t = DropGfxTables{Offsets: s.Offsets, ROMBase: s.ROMBase, Decompress: s.Decompress}
		}
	}
	if !ok {
		return nil, errors.New("underworldmap: no standing item graphics slots or shop item graphics in the ROM")
	}
	a, err := addressesFor(rom)
	if err != nil {
		return nil, err
	}
	e, err := newEmu(rom, a)
	if err != nil {
		return nil, err
	}
	if err = e.callLong(t.Decompress); err != nil {
		return nil, fmt.Errorf("underworldmap: DecompressAllItemGraphics: %w", err)
	}
	return &DropGfx{t: t, rom: rom, big: bytes.Clone(e.sys.WRAM[0x10000:0x20000])}, nil
}

func (d *DropGfx) rom16(addr uint32) uint16 {
	o := romOffset(addr)
	if int(o)+2 > len(d.rom) {
		return 0
	}
	return uint16(d.rom[o]) | uint16(d.rom[o+1])<<8
}

// source returns the graphics at v, a value of StandingItemGraphicsOffsets (an offset into ItemReceiptGraphicsROM,
// or with bit 15 an address in BigDecompressionBuffer): the top row at 0 and the bottom row at $200 (each 2 chrs), or
// nil.
func (d *DropGfx) source(v uint16) []byte {
	switch {
	case v == 0:
		return nil
	case v&0x8000 != 0:
		if int(v)+0x240 > len(d.big) {
			return nil
		}
		return d.big[v:]
	default:
		o := int(romOffset(d.t.ROMBase + uint32(v)))
		if o+0x240 > len(d.rom) {
			return nil
		}
		return d.rom[o:]
	}
}

// Upload calls f with each OBJ chr TransferItemToVRAM fills, and its tile (32 bytes, 4bpp), uploading the graphics at
// src (a value of StandingItemGraphicsOffsets, as ItemGFXStack has it) to VRAM word address target (ItemTargetStack):
// 2x2 chrs, the bottom row $100 words on.
func (d *DropGfx) Upload(src, target uint16, f func(chr uint16, tile []byte)) {
	g := d.source(src)
	// OBJ chrs start at $4000, 16 words each:
	if g == nil || target < 0x4000 || target >= 0x6000 || target&0x0F != 0 {
		return
	}
	c := (target - 0x4000) / 16
	for row := uint16(0); row < 2; row++ {
		for col := uint16(0); col < 2; col++ {
			o := int(row)*0x200 + int(col)*32
			f(c+row*0x10+col, g[o:o+32])
		}
	}
}

// Chrs calls f with each OBJ chr the slots show and its tile (32 bytes, 4bpp): slots is DynamicDropGFXSlots, as the
// player's WRAM has it, and underworld whether they are in the underworld (FreeUWGraphics), else in an area.
func (d *DropGfx) Chrs(slots []uint8, underworld bool, f func(chr uint16, tile []byte)) {
	table, n := d.t.OW, d.t.OWCount
	if underworld {
		table, n = d.t.UW, d.t.UWCount
	}
	for i := 0; i < n && i < len(slots); i++ {
		if slots[i] == 0 {
			continue
		}
		// the slot's VRAM word address, in name table 0:
		w := d.rom16(table + uint32(i)*2)
		if w >= 0x5000 {
			continue
		}
		d.Upload(d.rom16(d.t.Offsets+uint32(slots[i])*2), w, f)
	}
}
