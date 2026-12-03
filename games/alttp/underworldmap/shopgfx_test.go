package underworldmap

import (
	"bytes"
	"os"
	"testing"
)

// A randomizer's shops: for each of the first shops of ShopTable, the ROM's own SpritePrep_ShopKeeper queues the
// shop's items' graphics in the emulator, its TransferItemToVRAM uploads each to VRAM as the NMI does, and the chrs
// DropGfx's Upload draws from what ShopUploads finds on the stacks must be the VRAM's. Skipped unless ALTTP_RANDO_ROM
// names a randomizer ROM.
func TestShopGfx(t *testing.T) {
	path := os.Getenv("ALTTP_RANDO_ROM")
	if path == "" {
		t.Skip("ALTTP_RANDO_ROM not set")
	}
	rom, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tb, ok := FindShopGfxTables(rom)
	if !ok {
		t.Fatal("no shops' item graphics in the ROM")
	}
	t.Logf("ShopTable $%06x, !FREE_TILE $%04x, !FREE_TILE_ALT $%04x, StandingItemGraphicsOffsets $%06x", tb.Table,
		tb.FreeTile, tb.FreeTileAlt, tb.Offsets)
	if tb.FreeTile != 0x5C60 || tb.FreeTileAlt != 0x5A40 {
		t.Errorf("!FREE_TILE $%04x, !FREE_TILE_ALT $%04x; want $5C60, $5A40", tb.FreeTile, tb.FreeTileAlt)
	}
	d, err := NewDropGfx(rom)
	if err != nil {
		t.Fatal(err)
	}
	// TransferItemToVRAM: `REP #$21 : SEP #$10 : LDA.w ItemGFXPtr : BEQ .exit : BMI .wram_address`, then the
	// receipt's `ADC.w #ItemReceiptGraphicsROM`; ItemGFXTarget follows ItemGFXPtr:
	receipt := findSig(rom, receiptROMSig)
	if len(receipt) != 1 || !bytes.Equal(rom[receipt[0]-11:receipt[0]-7], []byte{0xC2, 0x21, 0xE2, 0x10}) {
		t.Fatal("TransferItemToVRAM not found")
	}
	transfer := busOf(receipt[0] - 11)
	gfxPtr := uint32(rom[receipt[0]-6]) | uint32(rom[receipt[0]-5])<<8
	prep := busOf(findSig(rom, shopTableSig)[0])

	a, err := addressesFor(rom)
	if err != nil {
		t.Fatal(err)
	}
	e, err := newEmu(rom, a)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.callLong(tb.Decompress); err != nil {
		t.Fatal(err)
	}
	o := int(romOffset(tb.Table))
	shops := 0
	for row := 0; row < 0x40 && rom[o+row*8] != 0xFF; row++ {
		r := rom[o+row*8 : o+row*8+8]
		id, room, door, shopType := r[0], uint16(r[1])|uint16(r[2])<<8, uint16(r[3])|uint16(r[4])<<8, r[5]
		if shopType&0x03 == 0 {
			continue
		}
		e.setWRAM16(0x00A0, room)
		// PreviousOverworldDoor, which shops without bit 6 check:
		e.setWRAM16(0x015099, door)
		e.setWRAM16(0x0226, 0)
		for i := 0; i < ItemStackMax; i++ {
			e.setWRAM16(ItemGFXStackWRAM&0xFFFF+uint32(2*i), 0)
			e.setWRAM16(ItemTargetStackWRAM&0xFFFF+uint32(2*i), 0)
		}
		if err = e.callLong(prep); err != nil {
			t.Fatalf("shop $%02x: SpritePrep_ShopKeeper: %v", id, err)
		}
		if got := e.wram8(0x015050); got != id {
			// another row of the room's comes first:
			continue
		}
		if !tb.InShop(rom, id, room) || tb.InShop(rom, id, room+1) {
			t.Errorf("shop $%02x: InShop wrong for room $%03x", id, room)
		}
		n := int(e.wram16(0x0226)) / 2
		var sources, targets [ItemStackMax]uint16
		for i := 0; i < n; i++ {
			sources[i] = e.wram16(ItemGFXStackWRAM&0xFFFF + uint32(2*i))
			targets[i] = e.wram16(ItemTargetStackWRAM&0xFFFF + uint32(2*i))
			e.setWRAM16(gfxPtr, sources[i])
			e.setWRAM16(gfxPtr+2, targets[i])
			if err = e.callLong(transfer); err != nil {
				t.Fatalf("shop $%02x: TransferItemToVRAM: %v", id, err)
			}
		}
		src, target := tb.ShopUploads(e.wram8(0x015051), sources[:], targets[:])
		chrs, blank := 0, 0
		for k := range src {
			if src[k] == 0 {
				continue
			}
			d.Upload(src[k], target[k], func(c uint16, tile []byte) {
				chrs++
				if bytes.Count(tile, []byte{0}) == len(tile) {
					blank++
				}
				v := e.ppu.VRAM[0x8000+int(c)*32 : 0x8000+int(c)*32+32]
				if !bytes.Equal(tile, v) {
					t.Errorf("shop $%02x item %d: chr $%03x % x; VRAM has % x", id, k, c, tile, v)
				}
			})
		}
		if want := 4 * min(int(shopType&0x03), n); chrs != want {
			t.Errorf("shop $%02x (type $%02x, %d queued): %d chrs; want %d", id, shopType, n, chrs, want)
		}
		if blank == chrs {
			t.Errorf("shop $%02x: its items' chrs are all blank", id)
		}
		t.Logf("shop $%02x room $%03x type $%02x: %d items queued, %d chrs", id, room, shopType, n, chrs)
		if shops++; shops == 6 {
			break
		}
	}
	if shops == 0 {
		t.Fatal("no shop prepared")
	}
}

// The vanilla game has none: its shops draw their items from the room's sprite sheets.
func TestShopGfx_Vanilla(t *testing.T) {
	rom, err := os.ReadFile("../../../../alttp-us.sfc")
	if err != nil {
		t.Skip(err)
	}
	if tb, ok := FindShopGfxTables(rom); ok {
		t.Errorf("found shops' item graphics in the vanilla ROM: %+v", tb)
	}
}
