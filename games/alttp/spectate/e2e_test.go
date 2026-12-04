package spectate

import (
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"o2/games/alttp/underworldmap"
	"o2/util/bsnesheadless"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The end-to-end check: the real game in bsnes-headless (see the bsnes-as repository's target-headless), a player
// snapshot read from its memory as a player's messages would carry it, and the spectator's frame of it compared with
// the emulator's own frame, with the HUD (BG3) turned off in both. Skipped unless the emulator, the US ROM and a save
// are next to the repository. Set O2_E2E_OUT to a directory to write each comparison there as a PNG (emulator |
// spectator | differences in red, pixels left out in blue).

const (
	e2eHeadless = "../../../../bsnes-as/bsnes/out/bsnes-headless"
)

// e2eROM and e2eSRAM are the ROM the game runs and the views draw from, and its save: the US ROM, or O2_E2E_ROM and
// O2_E2E_SRAM (a JP or randomizer ROM; the tests that only hold for the US ROM skip with them, see e2eUSOnly).
var (
	e2eROM  = envOr("O2_E2E_ROM", "../../../../alttp-us.sfc")
	e2eSRAM = envOr("O2_E2E_SRAM", "../../../../alttp-us.srm")
)

func envOr(k, v string) string {
	if e := os.Getenv(k); e != "" {
		return e
	}
	return v
}

// e2eROMData is the ROM the game runs, for the views.
func e2eROMData(t testing.TB) []byte {
	rom, err := os.ReadFile(e2eROM)
	if err != nil {
		t.Skip(err)
	}
	return rom
}

// e2eUSOnly skips a test whose cases hold for the US ROM only (its addresses, its save's progress) with another ROM.
func e2eUSOnly(t testing.TB) {
	if os.Getenv("O2_E2E_ROM") != "" {
		t.Skip("US ROM only")
	}
}

type headless struct {
	*bsnesheadless.Emu
	t *testing.T
	// ignore are the pixels compareFrame leaves out:
	ignore [256 * 224]bool
	// hud keeps BG3 (the HUD) on in the emulator's screenshots, and in the views' frames compared with them:
	hud bool
	// textParent is the message a choice is made in, as o2 would send it:
	textParent uint16
}

func startHeadless(t *testing.T) *headless {
	if _, err := os.Stat(e2eSRAM); err != nil {
		t.Skip(err)
	}
	h := &headless{Emu: bsnesheadless.Start(t, e2eHeadless, e2eROM, "--sram="+e2eSRAM), t: t}
	h.ScriptLoad()
	return h
}

// e2eOtherROMs are JP 1.0 and a randomizer built on it (VT), with saves, for the tests that run on them too:
var e2eOtherROMs = []struct{ name, rom, sram string }{
	{"JP", "../../../../alttp-jp.sfc", "../../../../alttp-jp.srm"},
	{"VT", "../alttpr - NoGlitches-standard-ganon_ry08z8Q5y5.sfc", "../alttpr - NoGlitches-standard-ganon_ry08z8Q5y5.o2.srm"},
}

// e2eEachROM runs body on e2eROM, then (unless O2_E2E_ROM chose one) on e2eOtherROMs that are there, as e2eROM.
func e2eEachROM(t *testing.T, body func(t *testing.T)) {
	t.Run("e2eROM", body)
	if os.Getenv("O2_E2E_ROM") != "" {
		return
	}
	for _, r := range e2eOtherROMs {
		if _, err := os.Stat(r.rom); err != nil {
			continue
		}
		rom, sram := e2eROM, e2eSRAM
		e2eROM, e2eSRAM = r.rom, r.sram
		t.Run(r.name, body)
		e2eROM, e2eSRAM = rom, sram
	}
}

func (h *headless) module() (uint8, uint8) {
	b := h.Read(0x7E0010, 2)
	return b[0], b[1]
}

// snapshot reads the player from the game's memory, as their location message, save data and map16 change log would
// tell.
func (h *headless) snapshot() *PlayerSnapshot {
	m, sub := h.module()
	p := &PlayerSnapshot{
		Name: "p", InGame: true, Module: m, SubModule: sub, SubSubModule: h.Read(0x7E00B0, 1)[0],
		DungeonEntrance: h.U16(0x7E010E), Dungeon: h.U16(0x7E040C),
		X: h.U16(0x7E0022), Y: h.U16(0x7E0020),
		XOffs:   int16(h.U16(0x7E00E2) - h.U16(0x7E011A)),
		YOffs:   int16(h.U16(0x7E00E8) - h.U16(0x7E011C)),
		Updated: time.Now(),
		SRAM:    h.Read(0x7EF000, 0x500),
	}
	if h.Read(0x7E001B, 1)[0] != 0 {
		p.Location = 0x010000 | uint32(h.U16(0x7E00A0))
		return p
	}
	area := h.U16(0x7E008A)
	p.Location = uint32(area)
	if area&0x40 != 0 {
		p.Location |= 1 << 17
	}
	// the area's map16 change log, as the player sends it (syncmap16.go):
	n := int(h.U16(0x7E04AC)) / 2
	pos, tiles := h.Read(0x7EF800, n*2), h.Read(0x7EFA00, n*2)
	p.Map16Loc = p.Location
	for i := 0; i < n; i++ {
		p.Map16 = append(p.Map16, Map16Entry{binary.LittleEndian.Uint16(pos[i*2:]), binary.LittleEndian.Uint16(tiles[i*2:])})
	}
	return p
}

// addSprites gives p the sprites on the screen from the PPU's OAM, as a player sends Link's: his chrs ($00-$3F)
// bound to a fact made of the OBJ VRAM they show, the others drawn from the common chrs, which the hub gets from VRAM
// too, and the PPU's sprite palettes. Sprites of name table 1 are the room's own, which players don't send; the
// comparison leaves out the pixels they cover.
func (h *headless) addSprites(p *PlayerSnapshot, hub *Hub) {
	for _, l := range h.Exec(`for (uint i = 0; i < 128; i++) { auto @o = ppu::oam[i]; ` +
		`message(fmtInt(o.x) + " " + fmtInt(o.y) + " " + fmtInt(o.character) + " " + fmtInt(o.vflip ? 1 : 0) + " " + ` +
		`fmtInt(o.hflip ? 1 : 0) + " " + fmtInt(o.priority) + " " + fmtInt(o.palette) + " " + fmtInt(o.size)); }`) {
		var v [8]int
		for k, f := range strings.Fields(l) {
			if k < 8 {
				v[k], _ = strconv.Atoi(f)
			}
		}
		x, y, chr := v[0], v[1], v[2]
		if y >= 0xE0 && y <= 0xF0 {
			continue
		}
		if chr >= 0x100 {
			size, ox := 8<<v[7], x
			if ox >= 0x100 {
				ox -= 0x200
			}
			for yy := y; yy < y+size && yy < 224; yy++ {
				for xx := max(ox, 0); xx < ox+size && xx < 256; xx++ {
					h.ignore[yy*256+xx] = true
				}
			}
			continue
		}
		p.Sprites = append(p.Sprites, Sprite{B: [5]uint8{
			uint8(x), uint8(y), uint8(chr), uint8(v[3]<<7 | v[4]<<6 | v[5]<<4 | v[6]<<1 | chr>>8&1), uint8(v[7]<<1 | x>>8&1),
		}})
	}
	obj := h.VRAM(0x4000, 0x1000)
	fact, common := make([]byte, 0x40*32), make([]byte, CommonChrSize)
	for i, w := range obj {
		if i < 0x400 {
			binary.LittleEndian.PutUint16(fact[i*2:], w)
		} else {
			binary.LittleEndian.PutUint16(common[i*2:], w)
		}
	}
	p.LinkFact = fact
	hub.SetCommonChrs([3][]byte{common, common, common})
	for c := 0; c < 0x40; c++ {
		p.Chrs[c] = Chr{OK: true, Fact: factLink, Tile: uint16(c)}
	}
	for i, l := range h.Exec(`for (uint k = 0x80; k < 0x100; k++) message(fmtHex(ppu::cgram[k], 4));`) {
		w, _ := strconv.ParseUint(l, 16, 16)
		p.Palettes[i/16][i%16] = uint16(w)
	}
	p.PalMask = 0xFF
	p.SpritesAt, p.SpritesXOffs, p.SpritesYOffs = time.Now(), p.XOffs, p.YOffs
}

// addOAM gives p its whole OAM table from the PPU's OAM, as MsgOAM carries it, with chrs $00-$3F bound and the
// common chrs and palettes as addSprites gives them; name table 1 comes from the views' loader (Scene.ObjChr).
func (h *headless) addOAM(p *PlayerSnapshot, hub *Hub) {
	h.addSprites(p, hub)
	h.ignore = [256 * 224]bool{}
	p.Sprites = nil
	for _, l := range h.Exec(`for (uint i = 0; i < 128; i++) { auto @o = ppu::oam[i]; ` +
		`message(fmtInt(o.x) + " " + fmtInt(o.y) + " " + fmtInt(o.character) + " " + fmtInt(o.vflip ? 1 : 0) + " " + ` +
		`fmtInt(o.hflip ? 1 : 0) + " " + fmtInt(o.priority) + " " + fmtInt(o.palette) + " " + fmtInt(o.size)); }`) {
		var v [8]int
		for k, f := range strings.Fields(l) {
			if k < 8 {
				v[k], _ = strconv.Atoi(f)
			}
		}
		x, y, chr := v[0], v[1], v[2]
		if y == 0xF0 {
			continue
		}
		p.OAM = append(p.OAM, Sprite{B: [5]uint8{
			uint8(x), uint8(y), uint8(chr), uint8(v[3]<<7 | v[4]<<6 | v[5]<<4 | v[6]<<1 | chr>>8&1), uint8(v[7]<<1 | x>>8&1),
		}})
	}
	p.OAMAt, p.OAMXOffs, p.OAMYOffs = time.Now(), p.XOffs, p.YOffs
	p.OAMSheets = [4]uint8(h.Read(0x7EC2FC, 4))
}

// screen turns BG3 off on the main and sub screens (the game copies its TM and TS shadows to the PPU every frame),
// the sprites too unless sprites, and with noSub the whole subscreen; runs a frame and returns the emulator's picture.
func (h *headless) screen(dir string, noSub, sprites bool) *image.NRGBA {
	return h.screenAfter(dir, noSub, sprites, nil)
}

// screenAfter is screen that calls before, if set, ahead of the frame shown: the game's memory then has the scroll
// the frame shows, which the NMI at its start writes to the PPU. After the frame, the memory has the next frame's,
// which differs while the screen scrolls by itself.
func (h *headless) screenAfter(dir string, noSub, sprites bool, before func()) *image.NRGBA {
	off := uint8(0x14)
	if sprites {
		off = 0x04
	}
	if h.hud {
		off &^= 0x04
	}
	tm := h.Read(0x7E001C, 2)
	ts := tm[1] &^ off
	if noSub {
		ts = 0
	}
	for i := 0; i < 2; i++ {
		h.Do("write $7e001c %02x%02x", tm[0]&^off, ts)
		if i == 1 && before != nil {
			before()
		}
		h.Do("frame 1")
	}
	path := filepath.Join(dir, "screen.bmp")
	h.Do("screenshot %s", path)
	img, err := readBMP(path)
	if err != nil {
		h.t.Fatal(err)
	}
	h.Do("write $7e001c %02x%02x", tm[0], tm[1])
	return img
}

// readBMP reads the uncompressed 24- or 32-bit BMP bsnes-headless writes.
func readBMP(path string) (*image.NRGBA, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) < 54 || string(b[:2]) != "BM" {
		return nil, fmt.Errorf("%s: not a BMP", path)
	}
	off := int(binary.LittleEndian.Uint32(b[10:]))
	w := int(int32(binary.LittleEndian.Uint32(b[18:])))
	hgt := int(int32(binary.LittleEndian.Uint32(b[22:])))
	bpp := int(binary.LittleEndian.Uint16(b[28:]))
	if bpp != 24 && bpp != 32 {
		return nil, fmt.Errorf("%s: %d bits per pixel", path, bpp)
	}
	topDown := hgt < 0
	if topDown {
		hgt = -hgt
	}
	stride := (w*bpp/8 + 3) &^ 3
	img := image.NewNRGBA(image.Rect(0, 0, w, hgt))
	for y := 0; y < hgt; y++ {
		row := off + (hgt-1-y)*stride
		if topDown {
			row = off + y*stride
		}
		for x := 0; x < w; x++ {
			p := b[row+x*bpp/8:]
			img.SetNRGBA(x, y, color.NRGBA{R: p[2], G: p[1], B: p[0], A: 0xFF})
		}
	}
	return img, nil
}

// lastStructural is the share of pixels of the last compareFrame whose colour isn't the one most of the pixels of
// the same colour in our frame have in the emulator's: what differs besides the palette.
var lastStructural = new(float64)

// animFrame returns the frame of the animated BG tiles the next frame's NMI uploads ($0ADC, from $7EA680 on), as a
// game frame for a scene whose tiles change every 9.
func (h *headless) animFrame() int {
	return int(h.U16(0x7E0ADC)-0xA680) / 0x400 * 9
}

// compareFrame renders p, with the animated BG tiles of game frame anim, and compares it with the emulator's picture,
// 5 bits per channel; it returns the share of pixels that differ.
func compareFrame(t *testing.T, h *Hub, p *PlayerSnapshot, emu *image.NRGBA, name string, noSub, noObjects bool, ignore *[256 * 224]bool, anim int) float64 {
	r := &Roster{Players: []*PlayerSnapshot{p}, Sectors: []uint32{p.Sector()}, MultiSector: true}
	rd := benchRenderer(t, h, r, p.Name)
	rd.noSub = noSub
	// the HUD only where the test sets its graphics (SetHUD) and keeps BG3 on in the emulator:
	rd.noHUD = h.hud.Load() == nil
	// the room's objects are sprites, which some screenshots leave out:
	rd.noObjects = noObjects
	// the emulator's screenshots are linear:
	rd.ramp = &LinearRamp
	return compareRendered(t, rd, p, emu, name, ignore, anim)
}

// compareRendered is compareFrame with a renderer of the test's, which keeps what it drew before (the last area's
// palette).
func compareRendered(t *testing.T, rd *renderer, p *PlayerSnapshot, emu *image.NRGBA, name string, ignore *[256 * 224]bool, anim int) float64 {
	r := &Roster{Players: []*PlayerSnapshot{p}, Sectors: []uint32{p.Sector()}, MultiSector: true}
	rd.frameAt = func(time.Time) int { return anim }
	buf := make([]byte, FrameSize)
	// the player's own camera: the snapshot must not look stale, or the view centers on Link:
	p.Updated = time.Now()
	if s := rd.render(buf, r, p.Name, p.Updated); s != StatusOK {
		t.Fatalf("%s: status %d", name, s)
	}
	// the scenes it asked for besides its own (the place a scrolling screen shows next), loaded:
	for deadline := time.Now().Add(20 * time.Second); !rd.loader.Idle(); {
		if time.Now().After(deadline) {
			t.Fatalf("%s: the loader never finished", name)
		}
		time.Sleep(time.Millisecond)
		rd.render(buf, r, p.Name, p.Updated)
	}
	if s := rd.render(buf, r, p.Name, p.Updated); s != StatusOK {
		t.Fatalf("%s: status %d", name, s)
	}
	pix := buf[FrameHeaderSize:]
	if emu.Rect.Dx() != 256 || emu.Rect.Dy() != 224 {
		t.Fatalf("%s: the emulator's picture is %v", name, emu.Rect)
	}
	out := image.NewNRGBA(image.Rect(0, 0, 256*3, 224))
	diff := 0
	for y := 0; y < 224; y++ {
		for x := 0; x < 256; x++ {
			e := emu.NRGBAAt(x, y)
			o := pix[(y*256+x)*4:]
			s := color.NRGBA{R: o[0], G: o[1], B: o[2], A: 0xFF}
			out.SetNRGBA(x, y, e)
			out.SetNRGBA(256+x, y, s)
			if ignore[y*256+x] {
				out.SetNRGBA(512+x, y, color.NRGBA{B: 0x80, A: 0xFF})
			} else if e.R>>3 != s.R>>3 || e.G>>3 != s.G>>3 || e.B>>3 != s.B>>3 {
				diff++
				out.SetNRGBA(512+x, y, color.NRGBA{R: 0xFF, A: 0xFF})
			} else {
				out.SetNRGBA(512+x, y, color.NRGBA{R: s.R / 3, G: s.G / 3, B: s.B / 3, A: 0xFF})
			}
		}
	}
	// how many pixels break a one-to-one mapping of our colours to the emulator's, for a palette the game filtered:
	mapped := map[color.NRGBA]map[color.NRGBA]int{}
	for y := 0; y < 224; y++ {
		for x := 0; x < 256; x++ {
			if ignore[y*256+x] {
				continue
			}
			s, e := out.NRGBAAt(256+x, y), emu.NRGBAAt(x, y)
			if mapped[s] == nil {
				mapped[s] = map[color.NRGBA]int{}
			}
			mapped[s][e]++
		}
	}
	structural := 0
	for _, m := range mapped {
		most, all := 0, 0
		for _, n := range m {
			all += n
			most = max(most, n)
		}
		structural += all - most
	}
	*lastStructural = float64(structural) / (256 * 224)
	if dir := os.Getenv("O2_E2E_OUT"); dir != "" {
		f, err := os.Create(filepath.Join(dir, name+".png"))
		if err == nil {
			_ = png.Encode(f, out)
			_ = f.Close()
		}
	}
	return float64(diff) / (256 * 224)
}

func TestEndToEnd(t *testing.T) {
	h := startHeadless(t)
	hub := NewHub(e2eROMData(t), nil)
	dir := t.TempDir()
	h.ALTTPPlaying()
	// the save is one at the opening, in Link's bed:
	if room := h.U16(0x7E00A0); h.Read(0x7E001B, 1)[0] == 0 || room != 0x0104 {
		t.Skipf("the save doesn't start at the opening (room $%03x)", room)
	}

	// limit is the share of pixels that may differ (besides the palette, if paletteFiltered):
	check := func(name string, paletteFiltered, noSub, sprites bool, limit float64) {
		anim := 0
		emu := h.screenAfter(dir, noSub, sprites, func() { anim = h.animFrame() })
		// the state of the frame shown:
		p := h.snapshot()
		if sprites {
			h.addSprites(p, hub)
		}
		share := compareFrame(t, hub, p, emu, name, noSub, !sprites, &h.ignore, anim)
		h.ignore = [256 * 224]bool{}
		t.Logf("%s: location $%06x scroll (%04x,%04x): %.2f%% of pixels differ, %.2f%% besides the palette", name,
			p.Location, uint16(p.XOffs), uint16(p.YOffs), share*100, *lastStructural*100)
		if paletteFiltered {
			share = *lastStructural
		}
		if share > limit {
			t.Errorf("%s: %.2f%% of pixels differ from the emulator's; want at most %.2f%%", name, share*100, limit*100)
		}
	}
	// the opening's night darkens the palette (a palette filter, which views don't draw), so only the picture is
	// compared, not its colours:
	check("house at night", true, false, false, 0)

	// later, with the palette back:
	h.Do("frame 600")
	check("house", false, false, false, 0)

	walk := func(button string, done func() bool) {
		h.Do("input 1 %s", button)
		for i := 0; i < 60 && !done(); i++ {
			h.Do("frame 4")
		}
		h.Do("input 1")
	}
	// out of bed (the first press only gets him up), then with Link, who is alone in the house:
	walk("right", func() bool { return false })
	h.Do("frame 60")
	walk("down", func() bool { return h.U16(0x7E0020) >= 0x2190 })
	h.Do("frame 30")
	if y := h.U16(0x7E0020); y < 0x2190 {
		t.Fatalf("Link didn't get out of bed: y $%04x", y)
	}
	check("house with Link", false, false, true, 0)

	// to the door's column, and out into the rain:
	walk("right", func() bool { return h.U16(0x7E0022) >= 0x0978 })
	walk("down", func() bool { m, _ := h.module(); return m != 0x07 })
	h.ALTTPWaitPlaying()
	h.Do("frame 60")
	if m, _ := h.module(); m != 0x09 {
		t.Fatalf("not outside: module $%02x", m)
	}
	// without the rain, which the game moves on its own (BG1's scroll), but with the door the game opened (the map16
	// change log):
	check("outside", false, true, false, 0)
	// with it; lightning flashes change the palette now and then:
	check("outside in the rain", true, false, false, 0.08)
}

// warpArea takes the game to (x, y) of an overworld area the way o2's debug area warp does: the overworld state the
// game keeps while Link is in a cave (underworldmap.AreaPlacement), left by module $08 from cave $0100, as from
// indoors. sram is written first ($7EF000 on).
func (h *headless) warpArea(area uint8, x, y uint16, sram map[uint32]uint8) {
	for a, v := range sram {
		h.Do("write $%06x %02x", a, v)
	}
	p := underworldmap.PlaceInArea(area, x, y)
	offs, vals := p.CacheWords()
	for i, o := range offs {
		h.Do("write $%06x %02x%02x", underworldmap.AreaCacheBase+uint32(o), uint8(vals[i]), uint8(vals[i]>>8))
	}
	gfx := h.Read(0x7E0AA0, 4)
	h.Do("write $%06x %02x%02x%02x%02x", underworldmap.AreaCacheBase+0x24, gfx[0], gfx[1], gfx[2], gfx[3])
	h.Do("write $7e0696 00000000")
	h.Do("write $7ef3ca %02x", area&0x40)
	room := uint16(underworldmap.AreaWarpRoom)
	h.Do("write $7e00a0 %02x%02x", uint8(room), uint8(room>>8))
	h.Do("write $7e010c 08")
	for _, a := range []uint32{0x7E004D, 0x7E0046, 0x7E005D, 0x7E0011, 0x7E00B0} {
		h.Do("write $%06x 00", a)
	}
	if h.Read(0x7E001B, 1)[0] == 0 {
		// from the overworld, as from indoors (see emitDebugAreaWarp), with the fixed colour the iris sets outdoors:
		h.Do("write $7e009c 204080")
		h.Do("write $7e001b 01")
	}
	h.Do("write $7e0010 0f")
	h.ALTTPWaitPlaying()
}

// Areas after the rain: the pyramid's sky (its overlay as the game uploads it, whose top row the rest of the area's
// load overwrites in WRAM), the animated BG tiles as VRAM has them, and a screen scrolling to the next area, which
// shows the area being entered beside the one left while the player still reports the one left.
func TestEndToEndAreas(t *testing.T) {
	h := startHeadless(t)
	hub := NewHub(e2eROMData(t), nil)
	dir := t.TempDir()
	h.ALTTPPlaying()

	// limit is the share of pixels that may differ:
	check := func(name string, p *PlayerSnapshot, emu *image.NRGBA, noSub bool, anim int, limit float64) {
		t.Helper()
		share := compareFrame(t, hub, p, emu, name, noSub, false, &h.ignore, anim)
		t.Logf("%s: location $%06x scroll (%04x,%04x): %.2f%% of pixels differ", name, p.Location, uint16(p.XOffs),
			uint16(p.YOffs), share*100)
		if share > limit {
			t.Errorf("%s: %.2f%% of pixels differ from the emulator's", name, share*100)
		}
	}

	// the top of the pyramid, with the moon pearl:
	h.warpArea(0x5B, 0x200, 0x60, map[uint32]uint8{0x7EF3C5: 3, 0x7EF357: 1})
	h.Do("frame 30")
	var p *PlayerSnapshot
	anim := 0
	emu := h.screenAfter(dir, false, false, func() { p, anim = h.snapshot(), h.animFrame() })
	check("pyramid", p, emu, false, anim, 0)

	// the animated tiles VRAM has over a few frames are the scene's frames:
	p = h.snapshot()
	scene, err := underworldmap.NewLoader(e2eROMData(t)).LoadArea(p.Area(), p.SRAM)
	if err != nil {
		t.Fatal(err)
	}
	if scene.AnimChr[0] == nil {
		t.Fatal("the pyramid's area has no animated tiles")
	}
	seen := map[int]bool{}
	for i := 0; i < 12; i++ {
		h.Do("frame 3")
		vram := h.VRAM(0x3C00, 0x200)
		k := -1
		for f, chr := range scene.AnimChr {
			match := true
			for j, w := range vram {
				if binary.LittleEndian.Uint16(chr[(0x3C00-0x2000)*2+j*2:]) != w {
					match = false
					break
				}
			}
			if match {
				k = f
			}
		}
		if k < 0 {
			t.Fatalf("VRAM's animated tiles are none of the scene's frames")
		}
		seen[k] = true
	}
	if len(seen) != 3 {
		t.Errorf("VRAM showed %d of the 3 frames of animated tiles in 36 frames", len(seen))
	}

	// down the path south of Link's house, from area $2C into $34:
	h.warpArea(0x2C, 0xE2, 0x1A0, map[uint32]uint8{0x7EF3C5: 3})
	h.Do("frame 30")
	left := h.snapshot().Location
	h.Do("input 1 down")
	for i := 0; i < 200; i++ {
		if m, sub := h.module(); m == 0x09 && sub != 0 {
			break
		}
		h.Do("frame 2")
	}
	h.Do("input 1")
	scrolled := 0
	for i := 0; i < 12; i++ {
		h.Do("frame 3")
		var p *PlayerSnapshot
		anim := 0
		emu := h.screenAfter(dir, true, false, func() { p, anim = h.snapshot(), h.animFrame() })
		if !isInScreenTransition(p.Module, p.SubModule) {
			break
		}
		if p.Location == left {
			t.Fatalf("still in area $%02x", left)
		}
		if int(p.YOffs)+underworldmap.ViewHeight > 0xC00 {
			scrolled++
		}
		// players report the area they leave until the screen has scrolled:
		p.Location = left
		// the game writes the next area's tiles to VRAM a line or so behind the scroll, so the bottom line it shows
		// first is still the area it leaves:
		check(fmt.Sprintf("scrolling %d", i), p, emu, true, anim, 1.0/underworldmap.ViewHeight)
	}
	if scrolled < 3 {
		t.Errorf("the screen showed the next area in %d frames checked; want 3 or more", scrolled)
	}
}

// The special areas ($8A $80 and up), entered as CheckForSpecialOverworldTrigger enters them from the area next to
// them: the view draws each as the game does, not the area of the same number less $80 (area $80, which has the
// Master Sword's grove and the place under the bridge, isn't the Lost Woods).
func TestEndToEndSpecialAreas(t *testing.T) {
	h := startHeadless(t)
	hub := NewHub(e2eROMData(t), nil)
	dir := t.TempDir()
	h.ALTTPPlaying()
	for _, c := range []struct {
		name string
		from uint8
		room uint16
		dir  uint8 // the trigger's direction ($67)
		// whether the player sends BG1's scroll: the grove's fog drifts, which the view only follows from it, and
		// under the bridge BG1 is $100 below BG2 (OverlayScroll):
		bg1 bool
	}{
		{"under the bridge", 0x2D, 0x181, 0x02, false},
		{"master sword", 0x00, 0x180, 0x08, true},
		{"zora", 0x0F, 0x182, 0x08, false},
	} {
		h.warpArea(c.from, 0x100, 0x100, map[uint32]uint8{0x7EF3C5: 3})
		h.Do("frame 30")
		// as CheckForSpecialOverworldTrigger does:
		h.Do("write $7e00a0 %02x%02x", uint8(c.room), uint8(c.room>>8))
		h.Do("write $7e0067 %02x", c.dir)
		h.Do("write $7e0410 %02x", c.dir)
		h.Do("write $7e0416 %02x", c.dir)
		x := uint8(4)
		for d := c.dir; ; {
			x--
			if d&1 != 0 {
				break
			}
			d >>= 1
		}
		h.Do("write $7e0418 %02x", x)
		h.Do("write $7e069c %02x", x)
		h.Do("write $7e0011 17")
		h.Do("write $7e0010 0b")
		for i := 0; ; i++ {
			if m, sub := h.module(); m == 0x0B && sub == 0 {
				break
			}
			if i == 600 {
				t.Fatalf("%s: never entered", c.name)
			}
			h.Do("frame 1")
		}
		h.Do("frame 30")
		var p *PlayerSnapshot
		anim := 0
		emu := h.screenAfter(dir, false, false, func() {
			p, anim = h.snapshot(), h.animFrame()
			if c.bg1 {
				p.BG1XOffs = int16(h.U16(0x7E00E0) - h.U16(0x7E011A))
				p.BG1YOffs = int16(h.U16(0x7E00E6) - h.U16(0x7E011C))
				p.BGOffsValid = true
			}
		})
		share := compareFrame(t, hub, p, emu, c.name, false, false, &h.ignore, anim)
		t.Logf("%s: location $%06x at (%04x,%04x) scroll (%04x,%04x): %.2f%% of pixels differ", c.name, p.Location,
			p.X, p.Y, uint16(p.XOffs), uint16(p.YOffs), share*100)
		if share > 0.01 {
			t.Errorf("%s: %.2f%% of pixels differ from the emulator's", c.name, share*100)
		}
	}
}

// Dark rooms, with and without the lamp: the castle's secret passage ($055, through entrance $32), whose 2 torches the
// room lights, and the cave $0F0 (entrance $06) without any, black but for the lamp's cone in front of Link, which the
// player's BG1 offsets place.
func TestEndToEndDarkRoom(t *testing.T) { e2eEachROM(t, testEndToEndDarkRoom) }

func testEndToEndDarkRoom(t *testing.T) {
	h := startHeadless(t)
	hub := NewHub(e2eROMData(t), nil)
	dir := t.TempDir()
	h.ALTTPPlaying()

	for _, c := range []struct {
		entrance uint8
		room     uint16
		lamp     uint8
		// sprites draws the sprites too: Link's palette 7 is in the color math, so he is as dark as the room:
		sprites bool
	}{
		{0x32, 0x055, 1, false}, {0x32, 0x055, 0, false}, {0x06, 0x0F0, 1, false}, {0x06, 0x0F0, 0, false},
		{0x06, 0x0F0, 1, true}, {0x06, 0x0F0, 0, true},
	} {
		name := fmt.Sprintf("dark room %03x lamp %d", c.room, c.lamp)
		if c.sprites {
			name += " sprites"
		}
		// from the overworld, after the opening:
		h.warpArea(0x1B, 0x200, 0x200, map[uint32]uint8{0x7EF3C5: 2})
		h.Do("write $7ef34a %02x", c.lamp)
		// through the iris, as o2's debug warp does (module $0F, then $06 from $010C):
		h.Do("write $7e010e %02x00", c.entrance)
		h.Do("write $7e010c 06")
		h.Do("write $7e0011 00")
		h.Do("write $7e00b0 00")
		h.Do("write $7e0010 0f")
		h.ALTTPWaitPlaying()
		h.Do("frame 60")
		var p *PlayerSnapshot
		anim := 0
		emu := h.screenAfter(dir, false, c.sprites, func() {
			p, anim = h.snapshot(), h.animFrame()
			// BG1's scroll, as o2 sends it (the cone's, by Link's direction):
			p.BG1XOffs = int16(h.U16(0x7E00E0) - h.U16(0x7E011A))
			p.BG1YOffs = int16(h.U16(0x7E00E6) - h.U16(0x7E011C))
			p.BGOffsValid = true
		})
		if p.Location != 0x010000|uint32(c.room) {
			t.Fatalf("%s: in $%06x", name, p.Location)
		}
		if h.Read(0x7EC005, 1)[0] == 0 {
			t.Fatalf("%s: not dark", name)
		}
		t.Logf("%s: TS %02x COLDATA % x, %d torches lit, lamp cone %d", name, h.Read(0x7E001D, 1)[0],
			h.Read(0x7E009C, 3), h.Read(0x7E045A, 1)[0], h.Read(0x7E0458, 1)[0])
		if c.sprites {
			h.addSprites(p, hub)
		}
		share := compareFrame(t, hub, p, emu, strings.ReplaceAll(name, " ", "_"), false, !c.sprites, &h.ignore, anim)
		h.ignore = [256 * 224]bool{}
		t.Logf("%s: scroll (%04x,%04x) BG1 (%04x,%04x): %.2f%% of pixels differ", name, uint16(p.XOffs),
			uint16(p.YOffs), uint16(p.BG1XOffs), uint16(p.BG1YOffs), share*100)
		if share > 0 {
			t.Errorf("%s: %.2f%% of pixels differ from the emulator's", name, share*100)
		}
	}
}

// A watched player's whole OAM table (MsgOAM): the enemies and NPCs on their screen drawn with the sprite sheets their
// name table 1 has (OAMSheets, which depend on the areas before: in these the game keeps the sheets of where Link
// was), compared with the emulator's frame with every sprite.
func TestEndToEndFullOAM(t *testing.T) {
	h := startHeadless(t)
	hub := NewHub(e2eROMData(t), nil)
	dir := t.TempDir()
	h.ALTTPPlaying()

	nameTable1 := 0
	for _, c := range []struct {
		name     string
		area     uint8
		x, y     uint16
		entrance uint8
	}{
		{name: "links house", area: 0x2C, x: 0x0100, y: 0x0100},
		{name: "east of the castle", area: 0x1E, x: 0x0200, y: 0x0200},
		{name: "desert", area: 0x30, x: 0x0200, y: 0x0200},
		{name: "castle", entrance: 0x04},
	} {
		h.warpArea(0x1B, 0x200, 0x200, map[uint32]uint8{0x7EF3C5: 2})
		if c.entrance != 0 {
			h.Do("write $7e010e %02x00", c.entrance)
			h.Do("write $7e010c 06")
			h.Do("write $7e0011 00")
			h.Do("write $7e00b0 00")
			h.Do("write $7e0010 0f")
			h.ALTTPWaitPlaying()
		} else {
			h.warpArea(c.area, c.x, c.y, map[uint32]uint8{0x7EF3C5: 2})
		}
		h.Do("frame 60")
		var p *PlayerSnapshot
		anim := 0
		emu := h.screenAfter(dir, false, true, func() {
			p, anim = h.snapshot(), h.animFrame()
			p.BG1XOffs = int16(h.U16(0x7E00E0) - h.U16(0x7E011A))
			p.BG1YOffs = int16(h.U16(0x7E00E6) - h.U16(0x7E011C))
			p.BGOffsValid = true
		})
		h.addOAM(p, hub)
		n1 := 0
		for _, o := range p.OAM {
			if o.B[3]&1 != 0 {
				n1++
			}
		}
		nameTable1 += n1
		share := compareFrame(t, hub, p, emu, "full_oam_"+strings.ReplaceAll(c.name, " ", "_"), false, false, &h.ignore, anim)
		t.Logf("%s: location $%06x, %d OAM entries (%d of name table 1): %.2f%% of pixels differ", c.name,
			p.Location, len(p.OAM), n1, share*100)
		if share > 0 {
			t.Errorf("%s: %.2f%% of pixels differ from the emulator's", c.name, share*100)
		}
	}
	if nameTable1 == 0 {
		t.Errorf("no sprites of name table 1 on any screen")
	}
}

// The HUD (BG3) as the game draws it: the magic meter, the selected item, rupees, bombs, arrows, keys and hearts from
// the player's save data and $0202, in an area and in a dungeon (where the keys show), with the HUD's chrs and
// palette as the emulator has them.
func TestEndToEndHUD(t *testing.T) { e2eEachROM(t, testEndToEndHUD) }

func testEndToEndHUD(t *testing.T) {
	h := startHeadless(t)
	h.hud = true
	hub := NewHub(e2eROMData(t), nil)
	dir := t.TempDir()
	h.ALTTPPlaying()
	// BG3's scroll in play, which views take to be 0:
	if x, y := h.U16(0x7E00E4), h.U16(0x7E00EA); x != 0 || y != 0 {
		t.Fatalf("BG3's scroll is (%d, %d)", x, y)
	}
	chr := make([]byte, 0, HUDChrSize)
	for _, w := range h.VRAM(0x7000, HUDChrSize/2) {
		chr = binary.LittleEndian.AppendUint16(chr, w)
	}
	var pal [HUDPaletteLen]uint16
	for i, l := range h.Exec(`for (uint k = 0; k < 32; k++) message(fmtHex(ppu::cgram[k], 4));`) {
		w, _ := strconv.ParseUint(l, 16, 16)
		pal[i] = uint16(w)
	}
	hub.SetHUD(chr, pal)
	// the HUD built by the ROM's RebuildHUD in the menus' emulator (see hudFromROM):
	for deadline := time.Now().Add(20 * time.Second); hub.menus() == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the menus' emulator wasn't made")
		}
	}

	for _, c := range []struct {
		name     string
		item     uint8
		sram     map[uint32]uint8
		entrance uint8
	}{
		{name: "start", sram: map[uint32]uint8{}},
		{name: "bow", item: 1, sram: map[uint32]uint8{
			0x7EF340: 2, 0x7EF377: 25, 0x7EF343: 7, 0x7EF362: 123, 0x7EF360: 123, 0x7EF36C: 0x50, 0x7EF36D: 0x2C,
			0x7EF36E: 0x44}},
		{name: "silver bow and half magic", item: 1, sram: map[uint32]uint8{
			0x7EF340: 4, 0x7EF377: 70, 0x7EF371: 7, 0x7EF343: 0, 0x7EF362: 0xE7, 0x7EF363: 3, 0x7EF360: 0xE7,
			0x7EF361: 3, 0x7EF36C: 0xA0, 0x7EF36D: 0x9C, 0x7EF36E: 0x80, 0x7EF37B: 1}},
		{name: "bottle", item: 16, sram: map[uint32]uint8{0x7EF34F: 2, 0x7EF35C: 2, 0x7EF35D: 4, 0x7EF36E: 0x07}},
		{name: "mirror in a dungeon", item: 20, entrance: 0x04, sram: map[uint32]uint8{0x7EF353: 2, 0x7EF36D: 0x05}},
	} {
		h.Do("write $7e0202 %02x", c.item)
		// after the rain, which the game moves on its own:
		c.sram[0x7EF3C5] = 2
		h.warpArea(0x2C, 0x0100, 0x0100, c.sram)
		if c.entrance != 0 {
			h.Do("write $7e010e %02x00", c.entrance)
			h.Do("write $7e010c 06")
			h.Do("write $7e0011 00")
			h.Do("write $7e00b0 00")
			h.Do("write $7e0010 0f")
			h.ALTTPWaitPlaying()
			h.Do("write $7ef36f 03")
		}
		// the item menu opened and closed, which rebuilds the HUD with the item selected:
		for i := 0; i < 2; i++ {
			h.Do("input 1 start")
			h.Do("frame 4")
			h.Do("input 1")
			for k := 0; k < 60; k++ {
				h.Do("frame 4")
				if m, _ := h.module(); (m == 0x0E) == (i == 0) && h.Read(0x7E0011, 1)[0] == 0 {
					break
				}
			}
		}
		if m, _ := h.module(); m == 0x0E {
			t.Fatalf("%s: the item menu didn't close", c.name)
		}
		h.Do("frame 30")
		var p *PlayerSnapshot
		anim := 0
		emu := h.screenAfter(dir, false, false, func() { p, anim = h.snapshot(), h.animFrame() })
		p.HUDItem, p.HUDItemValid = h.Read(0x7E0202, 1)[0], true
		// the screen below the HUD is the other tests'; compared here are the HUD's rows:
		for i := 64 * 256; i < len(h.ignore); i++ {
			h.ignore[i] = true
		}
		share := compareFrame(t, hub, p, emu, "hud_"+strings.ReplaceAll(c.name, " ", "_"), false, true, &h.ignore, anim)
		h.ignore = [256 * 224]bool{}
		t.Logf("%s: item %d: %.2f%% of pixels differ", c.name, p.HUDItem, share*100)
		if share > 0 {
			t.Errorf("%s: %.2f%% of pixels differ from the emulator's", c.name, share*100)
		}
	}
}
