package spectate

import (
	"math/bits"

	"o2/games/alttp/underworldmap"
)

// Dark rooms (Scene.LightsOut).
//
// The game shows a dark room with color math subtracting from BG1, BG2, the backdrop and sprites of palettes 4-7
// (CGADSUB $B3), and nothing halved: where the subscreen has no opaque pixel, the fixed colour is subtracted, which is
// grey at kLitTorchesColorPlus[torches lit] (31, 8, 4, 0), so with no torch lit the room, Link (palette 7) and the
// sprites of palettes 4-7 are black, and the sprites of palettes 0-3 are drawn as they are. With the lamp and no torch
// lit, BG1 is on the subscreen (Hud_RestoreTorchBackground: TS = 1), and BG1 holds the lamp's cones, which the room
// draws (RoomDraw_SingleLampCone, the "dark room BG2 mask" object): where a cone is opaque its colours are subtracted
// instead, lighting the room around Link. OrientLampLightCone scrolls BG1 so that the cone facing Link's direction is
// in front of him; players send that scroll as their BG1 offsets. Lighting a torch takes BG1 off the subscreen (TS = 0)
// and lowers the fixed colour. The views draw what the player's screen shows, so a dark room never shows more than
// the player sees.

// litTorchesColor is the game's kLitTorchesColorPlus: the fixed colour's intensity by the torches lit (3 or more: 0).
var litTorchesColor = [4]uint16{31, 8, 4, 0}

// sram offsets of the lamp ($7EF34A) and the progress flags ($7EF3C6):
const (
	sramLamp          = 0x34A
	sramProgressFlags = 0x3C6
)

// darkness is how the game lights the dark room a player is in.
type darkness struct {
	on bool
	// lamp is whether the room shows the lamp's cone (the player has the lamp, in the vanilla game), torches the
	// number of torches lit in the room:
	lamp    bool
	torches int
}

// darknessOf returns how the dark room s is lit for player p, with the torches the room lights as it loads and those
// the players in it lit (the game lights every player's torches in the room; see synctorches.go). Room $104 (Link's house) is lit once the uncle left
// (Module_PreDungeon), whatever its header says. The lamp's cone shows as menus' LampCone says for a randomizer's
// ROM (z3randomizer's LampCheck: without the lamp in the sewers, by the seed), else with the lamp; menus may be nil.
func darknessOf(s *underworldmap.Scene, roster *Roster, p *PlayerSnapshot, menus *underworldmap.Menus) (d darkness) {
	if !s.Wrap || !s.LightsOut {
		return
	}
	if s.Room == 0x104 && len(p.SRAM) > sramProgressFlags && p.SRAM[sramProgressFlags]&0x10 != 0 {
		return
	}
	d.on = true
	d.lamp = len(p.SRAM) > sramLamp && p.SRAM[sramLamp] != 0
	if menus != nil {
		if cone, ok := menus.LampCone(p.SRAM, p.Dungeon); ok {
			d.lamp = cone
		}
	}
	var lit uint16
	for _, o := range roster.Players {
		if o.TorchesValid && locationsEqual(o.Location, p.Location) {
			lit |= o.TorchesLit
		}
	}
	d.torches = int(s.LitTorches) + bits.OnesCount16(lit)
	return
}

// cone reports whether BG1 shows the lamp's cone: with the lamp and no torch lit.
func (d darkness) cone() bool {
	return d.on && d.lamp && d.torches == 0
}

// apply sets up sc, the screens of the lit room with BG2 property prop, as the game does for the dark room.
func (d darkness) apply(sc screens, prop uint8) screens {
	if !d.on {
		return sc
	}
	sc.math = 0xB3
	v := litTorchesColor[min(d.torches, 3)]
	sc.fixed = v | v<<5 | v<<10
	switch {
	case d.torches > 0:
		// lighting a torch clears TS:
		sc.sub = 0
	case d.lamp && prop&7 != 2:
		sc.sub = scrBG1
	}
	return sc
}

// lampConeScroll is OrientLampLightCone's BG1 scroll for a player whose client doesn't send BG1's, at BG2 scroll
// (x, y) with Link at (lx, ly), facing dir (link_direction_facing >> 1: up, down, left, right; doorways aren't known).
func lampConeScroll(x, y int, lx, ly uint16, dir int) (bx, by int) {
	tab0 := [4]uint16{0, 256, 0, 256}
	tab1 := [4]uint16{0, 0, 256, 256}
	tab2 := [4]int16{52, -2, 56, 6}
	tab3 := [4]int16{64, 64, 82, -176}
	tab4 := [4]uint16{128, 384, 160, 160}
	h, v := uint16(x), uint16(y)
	if dir < 2 {
		bx16 := h - (lx - 0x77) + tab0[dir]
		t := v - (ly - 0x58) + tab1[dir] + uint16(tab2[dir]) + uint16(tab3[dir])
		if int16(t) < 0 {
			t = 0
		}
		if t > tab4[dir] {
			t = tab4[dir]
		}
		by16 := t - uint16(tab3[dir])
		return int(bx16), int(by16)
	}
	by16 := v - (ly - 0x72) + tab1[dir]
	t := h - (lx - 0x58) + tab0[dir] + uint16(tab2[dir]) + uint16(tab3[dir])
	if int16(t) < 0 {
		t = 0
	}
	if t > tab4[dir] {
		t = tab4[dir]
	}
	bx16 := t - uint16(tab3[dir])
	return int(bx16), int(by16)
}
