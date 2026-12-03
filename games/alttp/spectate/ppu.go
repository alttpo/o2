package spectate

import (
	"o2/games/alttp/underworldmap"
)

// renderPPU draws a whole PPU screen (underworldmap.PPUScreen: the file select's) into pix (RGBA) as the SNES shows it
// in Mode 1 with 8x8 tiles: BG1 and BG2 4bpp, BG3 2bpp, the sprites, on the main screen (TM), in Mode 1's order
// (BG3's priority tiles in front with BGMODE bit 3), at the brightness INIDISP sets, or black in forced blank. Color
// math isn't drawn: the file select's adds the fixed colour, black.
func renderPPU(pix []byte, s *underworldmap.PPUScreen, ramp *Ramp) {
	const w, h = underworldmap.ViewWidth, underworldmap.ViewHeight
	if s.IniDisp&0x80 != 0 || s.IniDisp&0x0F == 0 {
		fillBlack(pix)
		return
	}
	vram := s.VRAM[:]
	word := func(a int) uint16 {
		o := a * 2 & 0xFFFF
		return uint16(vram[o]) | uint16(vram[o+1])<<8
	}
	// bgPixel returns BG bg's (0-2) colour index into CGRAM (0 transparent) and priority at screen (x, y).
	bgPixel := func(bg, x, y int) (uint8, bool) {
		sc := s.BGSC[bg]
		hofs, vofs := int(s.Scroll[bg][0]), int(s.Scroll[bg][1])
		if bg == 2 && s.Split > 0 && y >= s.Split {
			hofs, vofs = int(s.SplitScroll[0]), int(s.SplitScroll[1])
		}
		bx, by := (x+hofs)&0x1FF, (y+vofs+1)&0x1FF
		// the tilemap's screens, 32x32 each:
		wide, tall := sc&1 != 0, sc&2 != 0
		if !wide {
			bx &= 0xFF
		}
		if !tall {
			by &= 0xFF
		}
		scr := 0
		if bx >= 256 {
			scr++
		}
		if by >= 256 {
			if wide {
				scr += 2
			} else {
				scr++
			}
		}
		base := int(sc>>2) << 10
		t := word(base + scr*0x400 + (by&0xFF)>>3*32 + (bx&0xFF)>>3)
		tile := int(t & 0x3FF)
		fy, fx := by&7, bx&7
		if t&0x8000 != 0 {
			fy = 7 - fy
		}
		if t&0x4000 != 0 {
			fx = 7 - fx
		}
		bit := uint(7 - fx)
		var nba int
		switch bg {
		case 0:
			nba = int(s.BG12NBA&0x0F) << 12
		case 1:
			nba = int(s.BG12NBA>>4) << 12
		default:
			nba = int(s.BG34NBA&0x0F) << 12
		}
		pal := int(t >> 10 & 7)
		var c int
		if bg == 2 {
			p := word(nba + tile*8 + fy)
			c = int(p>>bit&1) | int(p>>(8+bit)&1)<<1
			if c == 0 {
				return 0, false
			}
			return uint8(pal*4 + c), t&0x2000 != 0
		}
		p0, p1 := word(nba+tile*16+fy), word(nba+tile*16+8+fy)
		c = int(p0>>bit&1) | int(p0>>(8+bit)&1)<<1 | int(p1>>bit&1)<<2 | int(p1>>(8+bit)&1)<<3
		if c == 0 {
			return 0, false
		}
		return uint8(pal*16 + c), t&0x2000 != 0
	}

	// the sprites, back to front, into a plane of colour index (128-255) and priority:
	var spr [w * h]uint8
	var sprPrio [w * h]int8
	for i := range sprPrio {
		sprPrio[i] = -1
	}
	sizes := [8][2]int{{8, 16}, {8, 32}, {8, 64}, {16, 32}, {16, 64}, {32, 64}, {16, 32}, {16, 32}}[s.OBSel>>5]
	objBase := int(s.OBSel&7) << 13
	objGap := (int(s.OBSel>>3&3) + 1) << 12
	for i := 127; i >= 0; i-- {
		e := s.OAM[i*4:]
		ext := s.OAM[0x200+i/4] >> (i % 4 * 2)
		x := int(e[0]) | int(ext&1)<<8
		if x >= 256 {
			x -= 512
		}
		y := int(e[1])
		size := sizes[ext>>1&1]
		attr := e[3]
		chr := int(e[2]) | int(attr&1)<<8
		pal := int(attr>>1&7)*16 + 128
		prio := int8(attr >> 4 & 3)
		for sy := 0; sy < size; sy++ {
			py := (y + sy) & 0xFF
			if py >= h {
				continue
			}
			ty := sy
			if attr&0x80 != 0 {
				ty = size - 1 - sy
			}
			for sx := 0; sx < size; sx++ {
				px := x + sx
				if px < 0 || px >= w {
					continue
				}
				tx := sx
				if attr&0x40 != 0 {
					tx = size - 1 - sx
				}
				c := chr&0x100 | (chr+tx>>3)&0x0F | (chr&0xF0+ty>>3<<4)&0xF0
				a := objBase + (c&0xFF)*16
				if c&0x100 != 0 {
					a += objGap
				}
				row, bit := ty&7, uint(7-tx&7)
				p0, p1 := word(a+row), word(a+8+row)
				ci := int(p0>>bit&1) | int(p0>>(8+bit)&1)<<1 | int(p1>>bit&1)<<2 | int(p1>>(8+bit)&1)<<3
				if ci == 0 {
					continue
				}
				spr[py*w+px] = uint8(pal + ci)
				sprPrio[py*w+px] = prio
			}
		}
	}

	bright := int(s.IniDisp & 0x0F)
	bg3First := s.BGMode&0x08 != 0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var c [3]uint8
			var p [3]bool
			for bg := 0; bg < 3; bg++ {
				if s.TM&(1<<bg) != 0 {
					c[bg], p[bg] = bgPixel(bg, x, y)
				}
			}
			i := y*w + x
			sc, sp := spr[i], sprPrio[i]
			if s.TM&0x10 == 0 {
				sc, sp = 0, -1
			}
			col := uint8(0)
			pick := func(ci uint8) bool {
				if ci != 0 {
					col = ci
					return true
				}
				return false
			}
			bgAt := func(bg int, hi bool) bool { return p[bg] == hi && pick(c[bg]) }
			sprAt := func(prio int8) bool { return sp == prio && pick(sc) }
			_ = bg3First && bgAt(2, true) ||
				sprAt(3) || bgAt(0, true) || bgAt(1, true) ||
				sprAt(2) || bgAt(0, false) || bgAt(1, false) ||
				sprAt(1) || !bg3First && bgAt(2, true) ||
				sprAt(0) || bgAt(2, false)
			v := s.CGRAM[col]
			r, g, b := int(v&0x1F), int(v>>5&0x1F), int(v>>10&0x1F)
			if bright < 15 {
				r, g, b = r*(bright+1)/16, g*(bright+1)/16, b*(bright+1)/16
			}
			o := i * 4
			pix[o], pix[o+1], pix[o+2], pix[o+3] = ramp[r], ramp[g], ramp[b], 0xFF
		}
	}
}
