package alttp

import (
	"encoding/binary"
	"o2/games/alttp/underworldmap"
	"o2/snes"
	"os"
	"testing"
)

// A randomizer's shop's items' graphics go to the views only while the local player is in the shop that queued them:
// in its room, and not in another room or an area after leaving it (the stacks and ShopId keep the shop's).
func TestShopUploads_OnlyInTheShop(t *testing.T) {
	path := os.Getenv("ALTTP_RANDO_ROM")
	if path == "" {
		t.Skip("ALTTP_RANDO_ROM not set")
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	g := &Game{rom: &snes.ROM{Contents: contents}, local: &Player{}}
	if g.shopGfx, g.shopGfxOK = underworldmap.FindShopGfxTables(contents); !g.shopGfxOK {
		t.Fatal("no shop item graphics in the ROM")
	}
	// ShopTable's first shop, with 3 items, queued after an entry of something else:
	o := int(g.shopGfx.Table>>16&0x7F)<<15 | int(g.shopGfx.Table&0x7FFF)
	id, room := contents[o], binary.LittleEndian.Uint16(contents[o+1:])
	var buf [fullOAMSize]byte
	buf[fullOAMShop], buf[fullOAMShop+1] = id, 0x03
	put := func(i int, src, target uint16) {
		binary.LittleEndian.PutUint16(buf[fullOAMSources+2*i:], src)
		binary.LittleEndian.PutUint16(buf[fullOAMTargets+2*i:], target)
	}
	put(0, 0x1234, 0x4EE0)
	for k := 0; k < 3; k++ {
		put(1+k, 0x8100+uint16(k), 0x5C60+0x20*uint16(k))
	}
	// an older shop's third item, which the latest's hides:
	put(5, 0x9999, 0x5CA0)
	want := [6]uint16{0x8100, 0x8101, 0x8102, 0x5C60, 0x5C80, 0x5CA0}
	for _, c := range []struct {
		name string
		loc  uint32
		want [6]uint16
	}{
		{"in the shop", 0x010000 | uint32(room), want},
		{"in another room", 0x010000 | uint32(room+1), [6]uint16{}},
		{"in an area", uint32(room), [6]uint16{}},
	} {
		g.local.Location = c.loc
		if got := g.shopUploads(buf[:]); got != c.want {
			t.Errorf("%s: % x; want % x", c.name, got, c.want)
		}
	}
	// no shop (a vanilla shop or none):
	g.local.Location = 0x010000 | uint32(room)
	buf[fullOAMShop+1] = 0xFF
	if got := g.shopUploads(buf[:]); got != ([6]uint16{}) {
		t.Errorf("ShopType $FF: % x; want none", got)
	}
}
