package spectate

import (
	"math"

	"o2/games/alttp/underworldmap"
)

// Ramp maps a 5-bit colour component to the 8 bits a frame shows.
type Ramp [32]uint8

// BsnesRamp is the colours bsnes-as shows at its defaults (target-bsnes's Program::updateVideoPalette, luminance
// and saturation 100%, gamma 150%): each component widened to 16 bits, gamma 1.5 applied to the lower half only, the
// top 8 bits kept. snes9x-emunwa's "bsnes colours" are the same table. (sfc/interface's Interface::color has a
// darker colorEmulation ramp, but target-bsnes doesn't draw with it; it made views look redder and more saturated.)
// Views draw with it.
var BsnesRamp = func() (t Ramp) {
	for i := range t {
		v := uint16(i<<3 | i>>2)
		v = v<<8 | v
		if v <= 32767 {
			v = uint16(32767 * math.Pow(float64(v)/32767, 1.5))
		}
		t[i] = uint8(v >> 8)
	}
	return
}()

// LinearRamp widens a component linearly (c<<3 | c>>2), as emulators without colour emulation do, and the map.
var LinearRamp = func() (t Ramp) {
	for i := range t {
		t[i] = uint8(i<<3 | i>>2)
	}
	return
}()

// screens is how the PPU is set up for a scene: the layers on the main screen (TM) and the subscreen (TS) (bit 0
// BG1, bit 1 BG2, bit 4 sprites), and the color math (CGADSUB: bit 7 subtract, bit 6 half, then the main screen's
// layers it applies to: bit 5 the backdrop, bit 4 sprites of palettes 4-7, bit 1 BG2, bit 0 BG1).
type screens struct {
	main, sub, math uint8
	// fixed is the fixed colour (COLDATA, BGR555), which the subscreen shows where none of its layers is opaque:
	fixed uint16
	// swap is set for a room, whose Layers.BG1 planes hold the PPU's BG2 (WRAM $7E2000) and Layers.BG2 the PPU's BG1
	// ($7E4000):
	swap bool
	// hud is BG3, the HUD, on the main screen with its palette hudPal, if not nil:
	hud    *hudPlane
	hudPal *[HUDPaletteLen]uint16
}

const (
	scrBG1 = 0x01
	scrBG2 = 0x02
	scrBG3 = 0x04
	scrOBJ = 0x10
	// mathBackdrop is CGADSUB's bit for the backdrop:
	mathBackdrop = 0x20
)

// screensOf returns how the game sets the PPU up for a scene. A room by its BG2 property ($0414), as
// Dungeon_ResetTorchBackgroundAndPlayer and the room load do for a lit room: BG2 and the sprites on the main screen,
// BG1 too for property 3; BG1 on the subscreen for properties 1, 2 and 4-7 (BG2 too for 2); color math $32 for 7,
// $62 for 4, else $20 (the backdrop shows the subscreen). An area: BG2 and the sprites on the main screen, its
// overlay (BG1) on the subscreen with its own color math (Overworld_LoadOverlays2).
func screensOf(s *underworldmap.Scene) screens {
	if !s.Wrap {
		if s.OverlayOn {
			return screens{main: scrBG2 | scrOBJ, sub: scrBG1, math: s.OverlayMath, fixed: s.FixedColor}
		}
		return screens{main: scrBG2 | scrOBJ, math: 0x20, fixed: s.FixedColor}
	}
	sc := screens{main: scrBG2 | scrOBJ, math: 0x20, swap: true, fixed: s.FixedColor}
	switch p := s.Effect & 7; p {
	case 0:
	case 3:
		sc.main |= scrBG1
	case 2:
		sc.sub = scrBG1 | scrBG2
	default:
		sc.sub = scrBG1
	}
	switch s.Effect {
	case 4:
		sc.math = 0x62
	case 7:
		sc.math = 0x32
	}
	return sc
}

// compose draws a screen into pix (RGBA). Each main screen pixel is its first opaque layer of sc.main in Mode 1's
// order with BG3's priority tiles in front (BGMODE $09, as the game sets it), front to back
//
//	BG3hi, S3, BG1hi, BG2hi, S2, BG1lo, BG2lo, S1, S0, BG3lo, backdrop (CGRAM 0)
//
// where BG3 is the HUD (sc.hud), drawn with its own palette. Where sc.math applies to that layer, the subscreen's colour is added or
// subtracted, and halved if asked: its first opaque layer of sc.sub (the same order without sprites), else the fixed
// colour, which is never halved (as the PPU does with CGWSEL's subscreen bit set, as the game has it). The math is
// done on the 5-bit components as the PPU's, and ramp turns them into the frame's 8 bits.
func compose(pix []byte, l *underworldmap.Layers, sp *spritePlane, cgram *[0x100]uint16, sc screens, ramp *Ramp) {
	none := zeroPlane[:]
	pick := func(p *underworldmap.Plane, on bool) []uint8 {
		if on {
			return p.Pix
		}
		return none
	}
	// the planes of the PPU's BG1 and BG2:
	b1l, b1h, b2l, b2h := l.BG1Lo, l.BG1Hi, l.BG2Lo, l.BG2Hi
	if sc.swap {
		b1l, b1h, b2l, b2h = b2l, b2h, b1l, b1h
	}
	m1l, m1h := pick(b1l, sc.main&scrBG1 != 0), pick(b1h, sc.main&scrBG1 != 0)
	m2l, m2h := pick(b2l, sc.main&scrBG2 != 0), pick(b2h, sc.main&scrBG2 != 0)
	s1l, s1h := pick(b1l, sc.sub&scrBG1 != 0), pick(b1h, sc.sub&scrBG1 != 0)
	s2l, s2h := pick(b2l, sc.sub&scrBG2 != 0), pick(b2h, sc.sub&scrBG2 != 0)
	sprites := sc.main&scrOBJ != 0
	sub, half := sc.math&0x80 != 0, sc.math&0x40 != 0
	hud := zeroPlane[:]
	var hudPal [HUDPaletteLen]uint16
	if sc.hud != nil {
		hud, hudPal = sc.hud[:], *sc.hudPal
	}
	for i := range sp {
		s := sp[i]
		prio := int8(-1)
		if s != 0 && sprites {
			prio = int8(s>>spritePrioShift) & 3
		}
		var c uint16
		var on bool
		isSprite := false
		h := hud[i]
		switch {
		case h&hudPrio != 0:
			c, on = hudPal[h&^hudPrio], sc.math&scrBG3 != 0
		case prio == 3:
			isSprite = true
		case m1h[i] != 0:
			c, on = cgram[m1h[i]], sc.math&scrBG1 != 0
		case m2h[i] != 0:
			c, on = cgram[m2h[i]], sc.math&scrBG2 != 0
		case prio == 2:
			isSprite = true
		case m1l[i] != 0:
			c, on = cgram[m1l[i]], sc.math&scrBG1 != 0
		case m2l[i] != 0:
			c, on = cgram[m2l[i]], sc.math&scrBG2 != 0
		case prio >= 0:
			isSprite = true
		case h != 0:
			c, on = hudPal[h], sc.math&scrBG3 != 0
		default:
			c, on = cgram[0], sc.math&mathBackdrop != 0
		}
		if isSprite {
			c, on = uint16(s)&0x7FFF, sc.math&scrOBJ != 0 && s&spriteMath != 0
		}
		r, g, b := int(c&0x1F), int(c>>5&0x1F), int(c>>10&0x1F)
		if on {
			d, halve := sc.fixed, false
			v := s1h[i]
			if v == 0 {
				v = s2h[i]
			}
			if v == 0 {
				v = s1l[i]
			}
			if v == 0 {
				v = s2l[i]
			}
			if v != 0 {
				d, halve = cgram[v], half
			}
			r = mathComponent(r, int(d&0x1F), sub, halve)
			g = mathComponent(g, int(d>>5&0x1F), sub, halve)
			b = mathComponent(b, int(d>>10&0x1F), sub, halve)
		}
		o := i * 4
		pix[o], pix[o+1], pix[o+2], pix[o+3] = ramp[r], ramp[g], ramp[b], 0xFF
	}
}

// mathComponent is the PPU's color math on one 5-bit component: x plus or minus y, clamped, halved if asked.
func mathComponent(x, y int, sub, halve bool) int {
	if sub {
		x -= y
		if x < 0 {
			x = 0
		}
		if halve {
			x >>= 1
		}
		return x
	}
	x += y
	if halve {
		return x >> 1
	}
	if x > 31 {
		x = 31
	}
	return x
}

// zeroPlane is a transparent plane, for the layers a screen doesn't have:
var zeroPlane [underworldmap.ViewWidth * underworldmap.ViewHeight]uint8
