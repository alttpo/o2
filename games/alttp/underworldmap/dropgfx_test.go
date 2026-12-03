package underworldmap

import (
	"encoding/hex"
	"os"
	"testing"
)

// A door or overworld randomizer's standing items' graphics slots: the hammer in the underworld's slot 5 (as it
// stands in Spectacle Rock Cave) shows chrs $EE-$EF and $FE-$FF with the tiles the game uploads there (read from the
// VRAM of a DR game showing it), its graphics coming from BigDecompressionBuffer, which DecompressAllItemGraphics
// builds. Skipped unless ALTTP_RANDO_ROM names a door or overworld randomizer ROM.
func TestDropGfx(t *testing.T) {
	path := os.Getenv("ALTTP_RANDO_ROM")
	if path == "" {
		t.Skip("ALTTP_RANDO_ROM not set")
	}
	rom, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tb, ok := FindDropGfxTables(rom)
	if !ok {
		t.Skip("no standing items' graphics slots in the ROM (not a door or overworld randomizer)")
	}
	t.Logf("StandingItemGraphicsOffsets $%06x, ItemReceiptGraphicsROM $%06x, FreeUWGraphics $%06x (%d), "+
		"FreeOWGraphics $%06x (%d), DecompressAllItemGraphics $%06x", tb.Offsets, tb.ROMBase, tb.UW, tb.UWCount, tb.OW,
		tb.OWCount, tb.Decompress)
	if tb.UWCount < 6 {
		t.Fatalf("%d underworld slots; want at least 6", tb.UWCount)
	}
	d, err := NewDropGfx(rom)
	if err != nil {
		t.Fatal(err)
	}
	want := map[uint16]string{
		0xEE: "000018002418ff00fb04817e817e817e000018183c3cffff81ff81ff81ff81ff",
		0xEF: "00004700ab45ad46572b231c552aae4500004747afefafef577f233f557faeef",
		0xFE: "ff003c183c183c183c183c183c181800ffff3c3c3c3c3c3c3c3c3c3c3c3c1818",
		0xFF: "bf4e7f1f3d1f3e1f3e1f1f0f0f030300bfff7f7f3f3f3f3f3f3f1f1f0f0f0303",
	}
	var slots [DropSlotsMax]uint8
	slots[5] = 0x09
	got := map[uint16]string{}
	d.Chrs(slots[:], true, func(c uint16, tile []byte) { got[c] = hex.EncodeToString(tile) })
	if len(got) != len(want) {
		t.Errorf("chrs %v; want $EE, $EF, $FE and $FF", got)
	}
	for c, w := range want {
		if got[c] != w {
			t.Errorf("chr $%02x: %s; want %s", c, got[c], w)
		}
	}
	// empty slots show nothing:
	n := 0
	d.Chrs(make([]uint8, DropSlotsMax), true, func(uint16, []byte) { n++ })
	d.Chrs(make([]uint8, DropSlotsMax), false, func(uint16, []byte) { n++ })
	if n != 0 {
		t.Errorf("%d chrs from empty slots", n)
	}
}

// ROMs without the slots: the vanilla game.
func TestDropGfx_Vanilla(t *testing.T) {
	rom, err := os.ReadFile("../../../../alttp-us.sfc")
	if err != nil {
		t.Skip(err)
	}
	if tb, ok := FindDropGfxTables(rom); ok {
		t.Errorf("found standing items' graphics slots in the vanilla ROM: %+v", tb)
	}
}
