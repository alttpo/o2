package spectate

import "time"

// Screen fades. The game blanks the screen while it loads a room or area (modules $06, $08, $0A, and the mosaic
// transition's loads), closes an iris around Link before (module $0F, and after a pendant's victory spin) and opens
// one after (module $10, and $07 submodule $0F), and fades the palette or the brightness out and back in around
// others (the mosaic transition into and out of the Lost Woods, falling into a hole, a crystal's victory, the mirror
// in a dungeon). Players don't send the brightness, the palette filter or the iris's window, so views go by the
// module: they fade the screen out over about as long as the game takes, show black while it loads, and fade the
// screen in again. The iris is drawn as a fade. A warp tile or the mirror on the overworld (module $09 submodule $23
// or $2C) washes the palette out to white, loads the other world's area, and brings its colors back from white; views
// wash the palette as the game's filter does, on the same frames (warpWash).
//
// While the screen fades out or is black, a player's location and camera can already be the next room's or area's
// (the game moves Link there while the screen is blank), so views keep showing the player as they were when the fade
// began (see renderer.draw).

type fadeKind uint8

const (
	fadeNone fadeKind = iota
	// fadeOut fades the screen to black over the fade's frames:
	fadeOut
	// fadeBlack shows black:
	fadeBlack
	// fadeIn fades the screen in from black over the fade's frames:
	fadeIn
	// fadeWarp washes the screen out to white and back, as a warp tile or the mirror takes the player to the other
	// world (see warpWash):
	fadeWarp
)

type fade struct {
	kind fadeKind
	// frames is how long the game takes, in frames at 60 a second:
	frames int
}

const (
	// irisFrames: the iris opens or closes by 7 pixels of radius a frame from 126 (IrisSpotlight_ConfigureTable),
	// which players were seen taking about 36 frames for:
	irisFrames = 36
	// filterFrames: ApplyPaletteFilter_bounce steps the palette 32 times, once a frame:
	filterFrames = 32
	// brightnessFrames: the brightness (INIDISP) counted down or up by one a frame:
	brightnessFrames = 15
	// warpFrames: the warp's palette filter (PaletteFilter_BlindingWhite) takes about this long, lag included (see
	// warpUpAt and warpDownAt):
	warpFrames = 200
	// warpSteps is how many steps take the palette to white, then back from it (PaletteFilter_StartBlindingWhite
	// turns it around at its 31st):
	warpSteps = 31
)

// warpUpAt and warpDownAt are the frames, from the warp's start, on which each of the palette filter's steps toward
// white and back from it shows, as the US ROM runs in bsnes. The filter steps every 2 frames after the first 8
// (PaletteFilter_InitializeWhiteFilter sets its counter to 8, then 2), but the frames on which AnimateMirrorWarp
// decompresses the other world's graphics lag, which spaces out the last steps to white and the first ones back. The
// steps back from white only show once MirrorWarp_LoadSpritesAndColors has loaded the new area's colors (until then
// the filter steps toward the white it began with), and they show the new area.
var warpUpAt, warpDownAt = func() (up, down [warpSteps]int) {
	for i := range up {
		up[i] = 8 + 2*i
		down[i] = 147 + 2*(i-5)
	}
	copy(up[26:], []int{65, 72, 80, 87, 94})
	copy(down[:], []int{121, 123, 130, 133, 140})
	return
}()

// warpWash is how far the warp's palette filter has gone after elapsed frames. The first 31 steps each move every
// color component one up toward white (PaletteFilter_RestoreAdditive), so after them the screen is white; the next
// ones move each one down from white toward the new area's colors (PaletteFilter_RestoreSubtractive). up is how many
// of the first steps have run, and down how many of the others.
func warpWash(elapsed float64) (up, down int) {
	// (a little over, so that a step lands on its frame despite rounding)
	f := int(elapsed + 1e-6)
	for up < warpSteps && warpUpAt[up] <= f {
		up++
	}
	for down < warpSteps && warpDownAt[down] <= f {
		down++
	}
	return up, down
}

// wash is the warp's palette filter at a frame: up steps toward white, then down steps back from it.
type wash struct{ up, down int }

// apply washes cgram as the filter does: the BG and sprite palettes but not the HUD's (colors $00-$1F) or sprite
// palette 5's second half ($D8-$DF), with the backdrop following color $20.
func (w wash) apply(cgram *[0x100]uint16) {
	if w == (wash{}) {
		return
	}
	for i := 0x20; i < 0xF0; i++ {
		if i >= 0xD8 && i < 0xE0 {
			continue
		}
		c, out := cgram[i], uint16(0)
		for sh := 0; sh < 15; sh += 5 {
			v := int(c >> sh & 0x1F)
			if w.down == 0 {
				v = min(v+w.up, 0x1F)
			} else {
				v = max(v, 0x1F-w.down)
			}
			out |= uint16(v) << sh
		}
		cgram[i] = out
	}
	cgram[0] = cgram[0x20]
}

// screenFade returns the fade the game is in at module, submodule and subsubmodule.
func screenFade(module, sub, subsub uint8) fade {
	switch module {
	case 0x06, 0x08, 0x0A:
		// loading a room or an area, with the screen forced blank:
		return fade{kind: fadeBlack}
	case 0x0F:
		// the iris closing before a room or area loads:
		return fade{fadeOut, irisFrames}
	case 0x10:
		// the iris opening on an area:
		return fade{fadeIn, irisFrames}
	case 0x07:
		switch sub {
		case 0x0F:
			// the iris opening on a room:
			return fade{fadeIn, irisFrames}
		case 0x19:
			// the mirror used in a dungeon:
			return fade{fadeOut, brightnessFrames}
		}
	case 0x09, 0x0B:
		if sub == 0x23 || sub == 0x2C {
			// a warp tile or the mirror (Module09_MirrorWarp; $2C bounces back off a tile the mirror can't land on):
			return fade{fadeWarp, warpFrames}
		}
		// the mosaic transition, into or out of the Lost Woods and the like (Overworld_StartMosaicTransition): the
		// palette fades out, the screen is blank while the next area loads and scrolls to it, and the next area's
		// palette fades in:
		switch {
		case sub == 0x0D:
			return fade{fadeOut, filterFrames}
		case sub >= 0x0E && sub <= 0x15:
			return fade{kind: fadeBlack}
		case sub == 0x16:
			return fade{fadeIn, filterFrames}
		}
	case 0x11:
		// falling into a hole: the palette fades out, the room loads, and the brightness comes back up:
		switch subsub {
		case 1:
			return fade{fadeOut, filterFrames}
		case 2, 3:
			return fade{kind: fadeBlack}
		case 4:
			return fade{fadeIn, brightnessFrames}
		}
	case 0x13:
		// a pendant: after the victory spin the iris closes, then the overworld loads:
		if sub >= 4 {
			return fade{fadeOut, irisFrames}
		}
	case 0x16:
		// a crystal: after the victory spin the brightness counts down:
		if sub >= 4 {
			return fade{fadeOut, brightnessFrames}
		}
	}
	return fade{}
}

// fadeState follows a view's player through fades.
type fadeState struct {
	// cur is the fade the player is in, and since when the view has seen them in it:
	cur   fade
	since time.Time
	// last is the player as the view last saw them outside of a fade out or blank, and held what the view keeps
	// showing while the screen fades out or is blank: last as the fade began:
	last, held *PlayerSnapshot
	// warped is warpedOf, the player in a warp, in the other world's area (see otherWorld):
	warped, warpedOf *PlayerSnapshot
}

// otherWorld returns p in the area a warp from area from takes them to: the same area in the other world. Players
// report the area they warp from until the warp is almost over (o2 and alttpo sample the location in a warp from
// subsubmodule 3 on), long after the screen shows the other one.
func (f *fadeState) otherWorld(p *PlayerSnapshot, from uint32) *PlayerSnapshot {
	if p.Location != from || from&0x010000 != 0 {
		return p
	}
	if f.warpedOf != p {
		c := *p
		c.Location = from ^ 0x40
		f.warped, f.warpedOf = &c, p
	}
	return f.warped
}

// update notes player p at now and returns the player to draw, the fade, the screen's brightness, 0 (black) to 1,
// and the warp's wash. While the screen fades out or is blank, and in a warp until the screen is white, the player
// drawn is the one held, unless p is still where they were; in a warp from then on, the player is drawn in the other
// world's area.
func (f *fadeState) update(p *PlayerSnapshot, now time.Time) (show *PlayerSnapshot, kind fadeKind, brightness float64, w wash) {
	fd := screenFade(p.Module, p.SubModule, p.SubSubModule)
	if fd != f.cur {
		f.cur, f.since = fd, now
	}
	elapsed := now.Sub(f.since).Seconds() * 60
	if fd.kind == fadeWarp {
		w.up, w.down = warpWash(elapsed)
	}
	show = p
	switch {
	case fd.kind == fadeNone, fd.kind == fadeIn:
		f.last, f.held = p, nil
	default:
		if f.held == nil {
			f.held = f.last
			if f.held == nil || f.held.Name != p.Name {
				f.held = p
			}
		}
		switch {
		case fd.kind == fadeWarp && w.down > 0:
			show = f.otherWorld(p, f.held.Location)
		case f.held.Location != p.Location:
			show = f.held
		}
	}
	switch fd.kind {
	case fadeOut:
		brightness = 1 - elapsed/float64(fd.frames)
	case fadeIn:
		brightness = elapsed / float64(fd.frames)
	case fadeBlack:
		brightness = 0
	default:
		brightness = 1
	}
	return show, fd.kind, min(max(brightness, 0), 1), w
}

// dim returns ramp darkened to brightness b (0-1), as the PPU's brightness scales the 5-bit components.
func dim(ramp *Ramp, b float64) *Ramp {
	if b >= 1 {
		return ramp
	}
	var d Ramp
	for i := range d {
		d[i] = ramp[int(float64(i)*b+0.5)]
	}
	return &d
}
