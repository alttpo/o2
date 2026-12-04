package underworldmap

import (
	"os"
	"testing"
)

// The ROMs' OverworldScreenSizeFlag is found where the overworld's loading code reads it, and the vanilla layout's
// parents are those of the game.
func TestAreaLayoutFor(t *testing.T) {
	if p := VanillaAreaLayout.Parent(0x0C); p != 0x03 {
		t.Errorf("parent of $0C: $%02X; want $03", p)
	}
	if p := VanillaAreaLayout.Parent(0x7F); p != 0x7F {
		t.Errorf("parent of $7F: $%02X; want $7F", p)
	}
	if p := VanillaAreaLayout.Parent(0x7E); p != 0x75 {
		t.Errorf("parent of $7E: $%02X; want $75", p)
	}
	// 8 large areas in each world:
	if n := len(VanillaAreaLayout.Areas()); n != 2*(64-8*3) {
		t.Errorf("%d areas", n)
	}
	for _, f := range []string{
		"../../../../alttp-us.sfc", "../alttp-jp-vanilla.sfc", "../alttpr - NoGlitches-standard-ganon_ry08z8Q5y5.sfc",
		"../DR_433935650_IAAAAgA4OAAAAAA=.sfc",
	} {
		t.Run(f, func(t *testing.T) { testAreaLayoutForROM(t, f) })
	}
}

// testAreaLayoutForROM reads the layout of the ROM in f, and of copies with the layout changed. Skipped if there's no f.
func testAreaLayoutForROM(t *testing.T, f string) {
	rom, err := os.ReadFile(f)
	if err != nil {
		t.Skip(err)
	}
	if l := AreaLayoutFor(rom); *l != *VanillaAreaLayout {
		t.Errorf("%s: not the vanilla layout", f)
	}
	// a layout of the ROM's own: the light world's large area at $00 moved a screen down, to $08 ($08, $09, $10,
	// $11), leaving $00 and $01 small:
	o := romOffset(0x02_A73B)
	if f == "../../../../alttp-us.sfc" {
		o = romOffset(0x02_A844)
	}
	mod := append([]byte(nil), rom...)
	mod[int(o)+0x00], mod[int(o)+0x01] = 0, 0
	mod[int(o)+0x10], mod[int(o)+0x11] = 0x20, 0x20
	l := AreaLayoutFor(mod)
	if l.Parent(0x01) != 0x01 || l.IsLarge(0x00) || l.Parent(0x11) != 0x08 || l.Parent(0x49) != 0x48 ||
		l.Size(0x48) != 2*AreaPixels {
		t.Errorf("%s: the ROM's own layout wasn't read: parent of $01 $%02X, of $11 $%02X", f, l.Parent(0x01),
			l.Parent(0x11))
	}
	// one that doesn't tile is taken as the vanilla layout:
	mod[int(o)+0x11] = 0
	if l := AreaLayoutFor(mod); *l != *VanillaAreaLayout {
		t.Errorf("%s: a layout that doesn't tile wasn't taken as the vanilla one", f)
	}
}
