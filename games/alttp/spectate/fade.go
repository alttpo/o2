package spectate

import "time"

// Screen fades. The game blanks the screen while it loads a room or area (modules $06, $08, $0A, and the mosaic
// transition's loads), closes an iris around Link before (module $0F, and after a pendant's victory spin) and opens
// one after (module $10, and $07 submodule $0F), and fades the palette or the brightness out and back in around
// others (the mosaic transition into and out of the Lost Woods, falling into a hole, a crystal's victory, the mirror
// in a dungeon). Players don't send the brightness, the palette filter or the iris's window, so views go by the
// module: they fade the screen out over about as long as the game takes, show black while it loads, and fade the
// screen in again. The iris is drawn as a fade.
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
)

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
}

// update notes player p at now and returns the player to draw, the fade and the screen's brightness, 0 (black) to 1.
// While the screen fades out or is blank the player drawn is the one held, unless p is still where they were.
func (f *fadeState) update(p *PlayerSnapshot, now time.Time) (show *PlayerSnapshot, kind fadeKind, brightness float64) {
	fd := screenFade(p.Module, p.SubModule, p.SubSubModule)
	if fd != f.cur {
		f.cur, f.since = fd, now
	}
	show = p
	switch fd.kind {
	case fadeNone, fadeIn:
		f.last, f.held = p, nil
	default:
		if f.held == nil {
			f.held = f.last
			if f.held == nil || f.held.Name != p.Name {
				f.held = p
			}
		}
		if f.held.Location != p.Location {
			show = f.held
		}
	}
	elapsed := now.Sub(f.since).Seconds() * 60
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
	return show, fd.kind, min(max(brightness, 0), 1)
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
