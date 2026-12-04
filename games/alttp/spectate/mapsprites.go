package spectate

import (
	"context"
	"encoding/binary"
	"time"

	"o2/games/alttp/underworldmap"
)

// The world map draws the players as their sprites, where it drew dots: a MapSprites stream sends each player's
// sprite list (Link, his follower and what he carries, throws and swings, as the views draw a player) as a small
// image whenever it changes, placed relative to the player's coordinates ($22, $20), which the map places the player
// by. While a stream is open the game publishes its roster as it does for views (Hub.HasMaps), with the local player
// and the facts of every player, not just the watched ones'. A player whose sprites are stale (not in a place the
// game hears their sprites in) keeps the last image sent.

// MapSprites is a world map's stream of the players' sprites.
type MapSprites struct {
	h      *Hub
	wakeCh chan struct{}
}

// OpenMapSprites opens a stream of the players' sprites for a world map; Close closes it.
func (h *Hub) OpenMapSprites() *MapSprites {
	m := &MapSprites{h: h, wakeCh: make(chan struct{}, 1)}
	h.mu.Lock()
	h.maps = append(h.maps, m)
	h.mu.Unlock()
	return m
}

// Close closes the stream.
func (m *MapSprites) Close() {
	h := m.h
	h.mu.Lock()
	for i, o := range h.maps {
		if o == m {
			h.maps = append(h.maps[:i], h.maps[i+1:]...)
			break
		}
	}
	h.mu.Unlock()
}

// HasMaps reports whether a world map's sprite stream is open.
func (h *Hub) HasMaps() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.maps) != 0
}

func (m *MapSprites) wake() {
	select {
	case m.wakeCh <- struct{}{}:
	default:
	}
}

// mapSpriteImage is a player's sprites drawn: the image's rectangle relative to the player's coordinates, and its
// RGBA pixels, with the player's coordinates and location it was drawn at, which the map places the image by: the
// positions the map gets otherwise come less often, and with them the sprites would jump.
type mapSpriteImage struct {
	dx, dy, w, h int
	rgba         []byte
	x, y         uint16
	location     uint32
}

// Run sends the players' sprites with send until ctx is done or send fails: a message for each player whose image
// changed, `u16 name length, name, i16 dx, i16 dy, u16 width, u16 height, u16 x, u16 y, u32 location`, then the RGBA
// pixels (none when the player has nothing to draw). A player's image is drawn so that (dx, dy) is its top left
// corner relative to the player's coordinates (x, y) in location.
func (m *MapSprites) Run(ctx context.Context, send func(msg []byte) error) error {
	ticker := time.NewTicker(frameInterval)
	defer ticker.Stop()
	var plane spritePlane
	var cgram [0x100]uint16
	// the snapshot each player's image was last drawn from, and the message last sent of it:
	drawn := map[string]*PlayerSnapshot{}
	sent := map[string][]byte{}
	dirty := true
	// when the players were last drawn: a change is sent as it comes, unless that's sooner than a frame after the
	// last, when the ticker sends it (a change waiting for the ticker would come up to a frame late, unevenly):
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-m.wakeCh:
			dirty = true
			if time.Since(last) < frameInterval {
				continue
			}
		case <-ticker.C:
		}
		if !dirty {
			continue
		}
		dirty = false
		last = time.Now()
		r := m.h.roster.Load()
		if r == nil {
			continue
		}
		now := time.Now()
		for _, p := range r.Players {
			if p.Name == "" || drawn[p.Name] == p {
				continue
			}
			if !p.InGame || isBadTimeToDraw(p.Module, p.SubModule) || now.Sub(p.SpritesAt) >= remoteSpritesStale {
				// keep the last image:
				continue
			}
			drawn[p.Name] = p
			img := drawMapSprite(&plane, p, &cgram, m.h.commonChrs(p))
			msg := mapSpriteMessage(p.Name, img)
			if string(msg) == string(sent[p.Name]) {
				continue
			}
			if err := send(msg); err != nil {
				return err
			}
			sent[p.Name] = msg
		}
	}
}

// drawMapSprite draws player p's sprite list, centred on their coordinates, and crops it to what it drew.
func drawMapSprite(plane *spritePlane, p *PlayerSnapshot, cgram *[0x100]uint16, common []byte) mapSpriteImage {
	const w, h = underworldmap.ViewWidth, underworldmap.ViewHeight
	at := mapSpriteImage{x: p.X, y: p.Y, location: p.Location}
	clear(plane[:])
	cx, cy := int(p.X)-w/2, int(p.Y)-h/2
	plane.drawPlayer(p, cx, cy, cgram, common)
	x0, y0, x1, y1 := w, h, 0, 0
	for y := 0; y < h; y++ {
		row := plane[y*w : y*w+w]
		for x, c := range row {
			if c&spriteOpaque == 0 {
				continue
			}
			x0, x1 = min(x0, x), max(x1, x+1)
			y0, y1 = min(y0, y), max(y1, y+1)
		}
	}
	if x1 <= x0 {
		return at
	}
	img := at
	img.dx, img.dy, img.w, img.h = x0-w/2, y0-h/2, x1-x0, y1-y0
	img.rgba = make([]byte, img.w*img.h*4)
	ramp := &BsnesRamp
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			c := plane[y*w+x]
			if c&spriteOpaque == 0 {
				continue
			}
			o := ((y-y0)*img.w + x - x0) * 4
			img.rgba[o] = ramp[c&31]
			img.rgba[o+1] = ramp[c>>5&31]
			img.rgba[o+2] = ramp[c>>10&31]
			img.rgba[o+3] = 0xFF
		}
	}
	return img
}

func mapSpriteMessage(name string, img mapSpriteImage) []byte {
	b := make([]byte, 0, 2+len(name)+16+len(img.rgba))
	b = binary.LittleEndian.AppendUint16(b, uint16(len(name)))
	b = append(b, name...)
	b = binary.LittleEndian.AppendUint16(b, uint16(int16(img.dx)))
	b = binary.LittleEndian.AppendUint16(b, uint16(int16(img.dy)))
	b = binary.LittleEndian.AppendUint16(b, uint16(img.w))
	b = binary.LittleEndian.AppendUint16(b, uint16(img.h))
	b = binary.LittleEndian.AppendUint16(b, img.x)
	b = binary.LittleEndian.AppendUint16(b, img.y)
	b = binary.LittleEndian.AppendUint32(b, img.location)
	return append(b, img.rgba...)
}
