package alttp

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// The views load a player's room with what they opened in it since they entered: their room state's chests and keys
// ($0403, saved 4 bits down) and its opened doors (the top 4 bits of $0401, saved in the word's top bits), which the
// game only saves when Link leaves the room.
func TestSpectateSRAM_CurrentRoom(t *testing.T) {
	p := &Player{Location: 0x010024, DungeonRoom: 0x24}
	p.SRAM.data = new([0x500]byte)
	p.SRAM.data[0x24*2] = 0x0F // quadrants seen
	p.Room = roomStateRemote{valid: true, room: 0x24, flags: 0x41}
	p.Doors = roomDoorsRemote{valid: true, room: 0x24, doors: 0x9F}
	got := binary.LittleEndian.Uint16(spectateSRAM(p)[0x24*2:])
	if want := uint16(0x0F | 0x41<<4 | 0x90<<8); got != want {
		t.Errorf("room flags %#04x; want %#04x", got, want)
	}
	if p.SRAM.data[0x24*2+1] != 0 {
		t.Errorf("the player's own save data changed")
	}
	// state of another room is left out:
	p.Room.room, p.Doors.room = 0x25, 0x25
	if got := binary.LittleEndian.Uint16(spectateSRAM(p)[0x24*2:]); got != 0x0F {
		t.Errorf("room flags %#04x with another room's state", got)
	}
}

// The item Link holds up goes with its tiles in MsgSpriteTiles after MsgSprites, which clears what was had of it.
func TestSpriteTiles_RoundTrip(t *testing.T) {
	g := &Game{}
	var tiles [receiptTilesSize]byte
	for i := range tiles {
		tiles[i] = byte(i)
	}
	sprites := []linkSprite{{index: 0x30, b: [5]uint8{0x40, 0x50, 0x24, 0x34, 0x02}, size: 1}}
	var b bytes.Buffer
	if err := SerializeSpriteTiles(&b, sprites, &tiles, false); err != nil {
		t.Fatal(err)
	}
	p := &Player{}
	p.SRAM.data = new([0x500]byte)
	if err := g.DeserializeSpriteTiles(p, bytes.NewReader(b.Bytes()[1:])); err != nil {
		t.Fatal(err)
	}
	if len(p.Sprites.tiled) != 1 || p.Sprites.tiled[0].b != sprites[0].b {
		t.Fatalf("sprites %+v", p.Sprites.tiled)
	}
	for k, c := range receiptChrs {
		if !bytes.Equal(p.Sprites.tiles[c], tiles[k*32:k*32+32]) {
			t.Errorf("chr $%02x's tile % x", c, p.Sprites.tiles[c])
		}
	}
	s := spectateSnapshot(nil, 0, p, nil, nil)
	if len(s.Sprites) != 1 || !s.Chrs[0x35].OK || !bytes.Equal(s.Chrs[0x35].Data, tiles[0x60:]) {
		t.Errorf("snapshot sprites %v, chr $35 %+v", s.Sprites, s.Chrs[0x35])
	}

	b.Reset()
	_ = SerializeSprites(&b, nil)
	if err := g.DeserializeSprites(p, bytes.NewReader(b.Bytes()[1:])); err != nil {
		t.Fatal(err)
	}
	if len(p.Sprites.tiled) != 0 {
		t.Errorf("MsgSprites kept %d sprites with tiles", len(p.Sprites.tiled))
	}
	b.Reset()
	if _ = SerializeSpriteTiles(&b, nil, &tiles, false); b.Len() != 0 {
		t.Errorf("sent with no sprites")
	}
	if _ = SerializeSpriteTiles(&b, nil, &tiles, true); !bytes.Equal(b.Bytes(), []byte{byte(MsgSpriteTiles), 0, 0}) {
		t.Errorf("the empty message is % x", b.Bytes())
	}
}

// An item Link holds up (ancilla $22) is captured from OAM and sent in MsgSpriteTiles with its tiles from $7EBD40,
// not in MsgSprites, where receivers would draw it from their own VRAM.
func TestLinkSprites_ItemReceiptWithTiles(t *testing.T) {
	h := newSpriteTestRig(t)
	e := h.gs.e
	for i := 0; i < receiptTilesSize; i++ {
		e.WRAM[receiptTilesWRAM+i] = uint8(0x80 + i)
	}
	e.WRAM[0x0C4A+2] = ancillaItemReceipt
	copy(e.WRAM[0x0800+0x10*4:], []byte{0x68, 0x50, 0x24, 0x34})
	e.WRAM[0x0A20+0x10] = 0x02
	h.gs.beforeEmulate = func() { e.SRAM[(remoteTableAddr+rtCaptureTTL)&0x7FFF] = 2 }

	var msg []byte
	for _, f := range h.sentPackets(6) {
		for _, p := range f {
			for _, m := range gameMessages(p.data) {
				if MessageType(m[0]) == MsgSprites {
					for i := 2; i+5 <= len(m); i += 5 {
						if m[i+2] == 0x24 {
							t.Errorf("the item receipt sent in MsgSprites: % x", m)
						}
					}
				}
				if MessageType(m[0]) == MsgSpriteTiles && len(m) > 3 {
					msg = m
				}
			}
		}
	}
	if msg == nil {
		t.Fatal("no MsgSpriteTiles sent")
	}
	want := []byte{byte(MsgSpriteTiles), 1, 0x68, 0x50, 0x24, 0x34, 0x02, 2, 0x24, 2}
	want = append(want, e.WRAM[receiptTilesWRAM:receiptTilesWRAM+0x40]...)
	want = append(want, 0x34, 2)
	want = append(want, e.WRAM[receiptTilesWRAM+0x40:receiptTilesWRAM+0x80]...)
	if !bytes.Equal(msg, want) {
		t.Errorf("sent % x\nwant % x", msg, want)
	}
}
