package underworldmap

import "encoding/binary"

// nmiSubroutineIndex ($17) is the NMI's upload to do, which LoadOverworldOverlay sets to nmiUpdateSubscreenOverlay
// once it has converted the overlay to BG1's tilemap rows in $7F2000:
const (
	nmiSubroutineIndex        = 0x17
	nmiUpdateSubscreenOverlay = 4
)

// captureOverlayUpload keeps what NMI_UpdateSubscreenOverlay uploads to BG1's tilemap (VRAM word $1000, four 32x32
// screens): 64 rows of $80 bytes from $7F2000, each to the VRAM address in the list at $7F4000 that Map16ToMap8 made
// along with them. It's called as LoadOverworldOverlay asks for the upload: loading an area takes the game more than
// a frame, so the NMI comes in the middle of it, before the rest of the load reuses the buffer and part of the
// overlay's map16 at $7E4000. The load asks for the same upload of BG2's tilemap (VRAM word $0000) later, which is
// left out.
func (e *emu) captureOverlayUpload() {
	w := e.sys.WRAM[:]
	if binary.LittleEndian.Uint16(w[0x14000:])&0x1000 == 0 {
		return
	}
	t := make([]uint16, overlayTiles*overlayTiles)
	for i := 0; i < 64; i++ {
		addr := int(binary.LittleEndian.Uint16(w[0x14000+i*2:]))
		src := w[0x12000+i*0x80:]
		for k := 0; k < 0x40; k++ {
			v := addr + k - 0x1000
			if v < 0 || v >= 0x1000 {
				continue
			}
			screen, o := v>>10, v&0x3FF
			row, col := screen>>1*32+o>>5, screen&1*32+o&31
			t[row*overlayTiles+col] = binary.LittleEndian.Uint16(src[k*2:])
		}
	}
	e.overlayUpload = t
}

// Overlays: what players changed in a room or area since it loaded, drawn over its Scene without changing it.

// ManipBase is a manipulable object's slot as the room loaded it ($0500, $0520, $0540 and $0560..$05C0; see o2's
// syncmanip.go).
type ManipBase struct {
	Type, ObjX, Pos uint16
	// Tiles are the replacement tiles drawn when it goes away: top left, bottom left, top right, bottom right:
	Tiles [4]uint16
}

// ManipState is a player's manipulable object (message 0x18).
type ManipState struct {
	Type, ObjX, Pos uint16
	Revealed        bool
	// Tiles are the replacement tiles the player's slot has, if HasTiles:
	Tiles    [4]uint16
	HasTiles bool
}

func manipIsPushBlock(t uint16) bool { return t < 0x0010 || t == 0xFFFF }

// readManip reads the manipulable objects' slots of the room loaded.
func (e *emu) readManip() (slots []ManipBase) {
	w := e.sys.WRAM[:]
	n := int(binary.LittleEndian.Uint16(w[0x0478:])) / 2
	if n > 16 {
		n = 16
	}
	for i := 0; i < n; i++ {
		u := func(base int) uint16 { return binary.LittleEndian.Uint16(w[base+i*2:]) }
		slots = append(slots, ManipBase{
			Type: u(0x0500), ObjX: u(0x0520), Pos: u(0x0540),
			Tiles: [4]uint16{u(0x0560), u(0x0580), u(0x05A0), u(0x05C0)},
		})
	}
	return
}

// SetMap16 draws a map16 change of an area (an entry of the game's change log: pos the offset into the map16 array
// $7E2000, tile the map16 tile) into ov: the tile's 4 map8 words on BG2.
func (s *Scene) SetMap16(ov *Overlay, pos, tile uint16) {
	if s.Defs == nil {
		return
	}
	m := int(pos&0x1FFF) / 2
	row, col := m/64, m%64
	if row*2+1 >= s.H || col*2+1 >= s.W {
		return
	}
	if ov[1] == nil {
		ov[1] = make(map[int]uint16)
	}
	for k := 0; k < 4; k++ {
		ov[1][(row*2+k>>1)*s.W+col*2+k&1] = s.Defs[(int(tile)*4+k)&0x3FFF]
	}
}

// manipTileOffsets are where a 16x16 object's 4 tiles go from its position, in the order of $0560..$05C0:
var manipTileOffsets = [4]uint16{0x00, 0x80, 0x02, 0x82}

// set16x16 draws 4 tilemap words at a manipulable object's position (an offset into $7E2000, $2000 set for the
// tilemap at $7E4000) as RoomDraw_16x16Single does.
func (s *Scene) set16x16(ov *Overlay, pos uint16, tiles [4]uint16) {
	bg := 0
	if pos&0x2000 != 0 {
		bg = 1
	}
	if ov[bg] == nil {
		ov[bg] = make(map[int]uint16)
	}
	for k, o := range manipTileOffsets {
		ov[bg][int((pos+o)&0x1FFF)/2] = tiles[k]
	}
}

// words16x16 reads the scene's 4 tilemap words at a position, in the same order.
func (s *Scene) words16x16(pos uint16) (tiles [4]uint16) {
	bg := 0
	if pos&0x2000 != 0 {
		bg = 1
	}
	for k, o := range manipTileOffsets {
		if t := int((pos+o)&0x1FFF) / 2; s.BG[bg] != nil && t < len(s.BG[bg]) {
			tiles[k] = s.BG[bg][t]
		}
	}
	return
}

// SetManip draws a player's manipulable objects into ov: each matched to the room's slot by its room data offset
// (and position, but for push blocks), revealed objects as their replacement tiles, push blocks moved from where
// the room loads them (a block that fell into a pit just leaves its replacement tiles).
func (s *Scene) SetManip(ov *Overlay, objs []ManipState) {
	for _, o := range objs {
		push := manipIsPushBlock(o.Type)
		var base *ManipBase
		for i := range s.Manip {
			b := &s.Manip[i]
			if b.ObjX != o.ObjX || manipIsPushBlock(b.Type) != push {
				continue
			}
			if !push && (b.Pos != o.Pos || b.Type != o.Type) {
				continue
			}
			base = b
			break
		}
		if base == nil {
			continue
		}
		switch {
		case !push:
			if o.Revealed {
				tiles := base.Tiles
				if o.HasTiles {
					tiles = o.Tiles
				}
				s.set16x16(ov, base.Pos, tiles)
			}
		case o.Type == 0x0004:
			// falling into a pit:
			s.set16x16(ov, base.Pos, base.Tiles)
		case o.Pos != base.Pos:
			// moved (a block still moving is drawn where it last rested, its Pos until it lands):
			block := s.words16x16(base.Pos)
			s.set16x16(ov, base.Pos, base.Tiles)
			s.set16x16(ov, o.Pos, block)
		}
	}
}
