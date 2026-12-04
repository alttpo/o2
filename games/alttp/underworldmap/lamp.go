package underworldmap

// The lamp's cone in dark rooms: the vanilla game shows it (BG1 on the subscreen, $1D = 1) when the player has the lamp
// ($7EF34A). z3randomizer decides with LampCheck instead, which also shows it without the lamp in the sewers (by the
// seed's LampConeSewers, or the Door Randomizer's LampCone in Hyrule Castle), always with its LampCone's bit 4 or
// LightConeModifier = 1, and never with LightConeModifier = $FF; the versions differ. It replaces the game's
// `LDA.b #$01 : STA.b $1D` at $01:F503 (JP 1.0, which the randomizers are built on) with `JSL SetOverlayIfLamp`,
// `JSL LampCheck : STA.b $1D : RTL`, which LampCone runs.

// romSetOverlayIfLampSite is where z3randomizer calls SetOverlayIfLamp:
const romSetOverlayIfLampSite = 0x01_F503

type lampKey struct {
	lamp    uint8
	dungeon uint16
}

// findSetOverlayIfLamp returns SetOverlayIfLamp's address in a randomizer ROM built on JP 1.0, from the JSL at
// romSetOverlayIfLampSite.
func findSetOverlayIfLamp(rom []byte) (uint32, bool) {
	if len(rom) < 0x8000 || rom[headerDestination] != 0x00 || rom[headerVersion] != 0 {
		return 0, false
	}
	o := romOffset(romSetOverlayIfLampSite)
	if int(o)+4 > len(rom) || rom[o] != 0x22 {
		return 0, false
	}
	return uint32(rom[o+1]) | uint32(rom[o+2])<<8 | uint32(rom[o+3])<<16, true
}

// LampCone reports whether a dark room shows the lamp's cone for a player with save data sram in dungeon ($040C), as
// the ROM's LampCheck decides; ok is false for a ROM without it, where the cone shows with the lamp.
func (m *Menus) LampCone(sram []byte, dungeon uint16) (cone, ok bool) {
	if !m.lampOK {
		return false, false
	}
	k := lampKey{dungeon: dungeon}
	if len(sram) > 0x34A {
		k.lamp = sram[0x34A]
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.lampMemo[k]; ok {
		return c, true
	}
	e := m.e
	if m.owner != nil {
		m.owner.save()
		m.owner = nil
	}
	e.restore()
	w := e.sys.WRAM[:]
	w[wramSaveData+0x34A] = k.lamp
	w[wramDungeon], w[wramDungeon+1] = uint8(dungeon), uint8(dungeon>>8)
	w[0x1D] = 0xEE
	if err := e.callLong(m.setOverlayIfLamp); err != nil || w[0x1D] == 0xEE {
		return false, false
	}
	c := w[0x1D] != 0
	m.lampMemo[k] = c
	return c, true
}
