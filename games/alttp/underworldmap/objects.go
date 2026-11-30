package underworldmap

// Room objects: the sprites of a room that aren't enemies (crystal switches, statues, pull switches, NPCs, keys and
// the like), drawn by the spectator's views as the room loads them. The loader's emulator loads the room's sprite
// graphics sheets, and then, for each such sprite the room loaded, runs the game's sprites for a few frames with that
// one alone, the screen centered on it, and keeps the OAM entries it drew, in the underworld's coordinates. They're
// drawn as they were then: objects that move (statues pushed, NPCs walking) aren't followed.

// ObjectSprite is an OAM entry a room object drew, at (X, Y) in the underworld's coordinates: chr, attributes
// (vhoopppN) and 16x16 if Large. Type is the sprite type that drew it.
type ObjectSprite struct {
	X, Y  int
	Chr   uint8
	Attr  uint8
	Large bool
	Type  uint8
}

// SpriteTypeCrystalSwitch is the crystal switch, whose palette follows the switches' state (CrystalSwitchPalette):
const SpriteTypeCrystalSwitch = 0x1E

// CrystalSwitchPalette returns the attributes of a crystal switch's OAM entry for the switches' state: palette 1
// for state 0, 2 for state 1 (kCrystalSwitchPal).
func CrystalSwitchPalette(attr, state uint8) uint8 {
	pal := [2]uint8{2, 4}
	return attr&^0x0E | pal[state&1]
}

// objectSpriteTypes are the sprite types drawn as room objects:
var objectSpriteTypes = func() (t [0x100]bool) {
	for _, n := range []uint8{
		0x04, 0x05, 0x06, 0x07, // pull switches
		0x14,                   // Thieves' Town's grate
		0x16,                   // Sahasrahla, Aginah
		0x1A, 0x1C, 0x1E, 0x1F, // smithy, statue, crystal switch, sick kid
		0x21,                                     // water switch
		0x25, 0x28, 0x29, 0x2A, 0x2B, 0x2C, 0x2D, // talking tree, hint NPC, villagers
		0x2E, 0x2F, 0x30, 0x31, 0x32, 0x33, 0x34, 0x35, 0x36, 0x38, 0x39, 0x3A, 0x3C, 0x3D,
		0x62, 0x65, // Master Sword, archery guy
		0x73, 0x75, 0x76, 0x78, // uncle, priest, bottle merchant, Zelda, Sahasrahla's wife
		0xAB, 0xAD, 0xB3, 0xB4, 0xB5, 0xB6, 0xB7, 0xBB, 0xBC, // maidens, old man, plaque, chest, shopkeepers...
		0xE4, 0xE5, 0xE7, 0xE8, 0xE9, 0xEB, // keys, mushroom, fake Master Sword, assistant, heart piece
		0xEE, 0xF2, // castle mantle, medallion tablet
	} {
		t[n] = true
	}
	return
}()

// objectChrSize is the OBJ chrs: name tables 0 and 1, VRAM words $4000-$5FFF (OBJSEL $02), 512 chrs of 4bpp:
const (
	objectChrVRAM = 0x8000
	objectChrSize = 0x200 * 32
)

// readObjChr reads the OBJ chrs the room or area just loaded has into s.ObjChr, if readRoomObjects didn't: its sprite
// sheets, which players' whole OAM tables show (the enemies, NPCs and items of the spectate views). A failure leaves
// them out.
func (e *emu) readObjChr(s *Scene) {
	if s.ObjChr != nil || e.pcLoadSpriteSheets == 0 {
		return
	}
	if err := e.call(e.pcLoadSpriteSheets); err != nil {
		return
	}
	s.ObjChr = append([]byte(nil), e.ppu.VRAM[objectChrVRAM:objectChrVRAM+objectChrSize]...)
}

// readRoomObjects reads the objects of the room just loaded into s.Objects and their tiles into s.ObjChr. A failure
// leaves the room without objects.
func (e *emu) readRoomObjects(s *Scene) {
	if e.pcLoadSpriteSheets == 0 || e.a.handleAllSprites == 0 {
		return
	}
	w := e.sys.WRAM[:]
	var slots []int
	for k := 15; k >= 0; k-- {
		if w[0x0DD0+k] != 0 && objectSpriteTypes[w[0x0E20+k]] {
			slots = append(slots, k)
		}
	}
	if len(slots) == 0 {
		return
	}
	if err := e.call(e.pcLoadSpriteSheets); err != nil {
		return
	}
	s.ObjChr = append([]byte(nil), e.ppu.VRAM[objectChrVRAM:objectChrVRAM+objectChrSize]...)

	var low [0x2000]byte
	copy(low[:], w[:0x2000])
	follower := w[0xF3CC]
	defer func() {
		copy(w[:0x2000], low[:])
		w[0xF3CC] = follower
	}()
	for _, k := range slots {
		copy(w[:0x2000], low[:])
		typ := w[0x0E20+k]
		for j := 0; j < 16; j++ {
			if j != k {
				w[0x0DD0+j] = 0
			}
		}
		// nothing else draws: no overlords, ancillae, garnish or follower:
		clear(w[0x0B00:0x0B08])
		clear(w[0x0C4A:0x0C54])
		clear(w[0x1F800 : 0x1F800+0x1E])
		w[0xF3CC] = 0
		sx := int(w[0x0D10+k]) | int(w[0x0D30+k])<<8
		sy := int(w[0x0D00+k]) | int(w[0x0D20+k])<<8
		// the screen centered on the sprite, and Link below it:
		scrollX, scrollY := uint16(sx-0x78), uint16(sy-0x70)
		for _, a := range []uint32{0xE0, 0xE2} {
			e.setWRAM16(a, scrollX)
		}
		for _, a := range []uint32{0xE6, 0xE8} {
			e.setWRAM16(a, scrollY)
		}
		e.setWRAM16(0x22, uint16(sx))
		e.setWRAM16(0x20, uint16(sy+0x40))
		w[0x10], w[0x11], w[0x1B] = 0x07, 0x00, 0x01
		ok := true
		// the first frame initializes the sprite (state 8), the next ones draw it:
		for f := 0; f < 3 && ok; f++ {
			for i := 0; i < 0x80; i++ {
				w[0x0801+i*4] = 0xF0
			}
			clear(w[0x0A20:0x0AA0])
			ok = e.call(e.pcRunSprites) == nil
		}
		if !ok {
			continue
		}
		for i := 0; i < 0x80; i++ {
			o := 0x0800 + i*4
			y := int(w[o+1])
			if y == 0xF0 {
				continue
			}
			ext := w[0x0A20+i]
			x := int(w[o]) | int(ext&1)<<8
			if x >= 0x100 {
				x -= 0x200
			}
			if y >= 0xF0 {
				y -= 0x100
			}
			s.Objects = append(s.Objects, ObjectSprite{
				X: x + int(scrollX), Y: y + int(scrollY), Chr: w[o+2], Attr: w[o+3], Large: ext&2 != 0, Type: typ,
			})
		}
	}
}
