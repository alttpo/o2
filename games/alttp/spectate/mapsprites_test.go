package spectate

import (
	"encoding/binary"
	"testing"
)

// TestMapSprite: a player's sprites are cropped to what they draw and placed relative to the player's coordinates:
// a sprite at screen (100, 50) drawn with scroll offsets (0x1000, 0x0800) is at (0x1064, 0x0832) in the world, which is
// (-0x0C, -0x0E) from a player at (0x1070, 0x0840).
func TestMapSprite(t *testing.T) {
	tile := make([]byte, 32)
	for i := 0; i < 8; i++ {
		tile[2*i] = 0xFF // colour 1 everywhere
	}
	p := &PlayerSnapshot{X: 0x1070, Y: 0x0840, SpritesXOffs: 0x1000, SpritesYOffs: 0x0800, PalMask: 1}
	p.Palettes[0][1] = 0x001F // red
	p.Chrs[0] = Chr{OK: true, Data: tile}
	p.Sprites = []Sprite{{B: [5]uint8{100, 50, 0x00, 0x00, 0}}}
	var plane spritePlane
	var cgram [0x100]uint16
	img := drawMapSprite(&plane, p, &cgram, nil)
	if img.dx != -0x0C || img.dy != -0x0E || img.w != 8 || img.h != 8 {
		t.Fatalf("got (%d, %d) %dx%d; want (-12, -14) 8x8", img.dx, img.dy, img.w, img.h)
	}
	if img.rgba[0] != 0xFF || img.rgba[1] != 0 || img.rgba[2] != 0 || img.rgba[3] != 0xFF {
		t.Errorf("pixel 0 is %v; want opaque red", img.rgba[:4])
	}
	msg := mapSpriteMessage("ab", img)
	if n := binary.LittleEndian.Uint16(msg); n != 2 || string(msg[2:4]) != "ab" || int16(binary.LittleEndian.Uint16(msg[4:])) != -12 ||
		len(msg) != 2+2+16+8*8*4 || binary.LittleEndian.Uint16(msg[12:]) != 0x1070 {
		t.Errorf("message %v", msg[:12])
	}
	// nothing drawn:
	p.Sprites = nil
	if img = drawMapSprite(&plane, p, &cgram, nil); img.w != 0 || img.rgba != nil || img.x != 0x1070 {
		t.Errorf("expected no image; got %dx%d", img.w, img.h)
	}
}
