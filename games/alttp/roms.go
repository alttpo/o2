package alttp

import (
	"fmt"
	"log"
	"o2/snes"
	"strings"
)

type romFunction int

const (
	fnUpdatePaletteArmorGloves romFunction = iota
	fnUpdatePaletteSword
	fnUpdatePaletteShield
	fnDecompGfxSword
	fnDecompGfxShield
	fnLoadSpriteGfx
	fnOverworldFinishMirrorWarp
	fnOverworldCreatePyramidHole
	// Overworld_AlterWeathervane and OpenGargoylesDomain: draw the destroyed weathervane (area $18) and the opened
	// Thieves' Town entrance (area $58) and set bit $20 of the area's flags; JSL, RTL, return in 8-bit mode:
	fnOverworldAlterWeathervane
	fnOverworldOpenGargoylesDomain
	// FireRodShot_BecomeSkullWoodsFire: lights the fire around the Skull Woods entrance (ancilla $34) and starts its
	// entrance animation ($04C6 = 2); JSL in 8-bit mode:
	fnSkullWoodsFire
	fnResetSpriteProperties
	fnToggleStarTileGraphics
	// Overworld_DrawMap16_Persist: A = map16 tile, X = tilemap offset, 16-bit A/X/Y; writes $7E2000,X and queues a
	// stripe to draw it into the BG tilemap in VRAM:
	fnOverworldDrawMap16Persist
	// RoomDraw_16x16Single: Y = manipulable slot * 2, 16-bit A/X/Y; draws the slot's replacement tiles ($0560..$05C0)
	// at its tilemap position ($0540) into $7E2000, its attributes into $7F2000 and queues a stripe for VRAM. It ends
	// with RTS so it is called through fnBank01RTL (see asm.Emitter.JSRBanked):
	fnRoomDraw16x16Single
	// an RTL instruction in bank $01, used as the return address to call RTS routines in bank $01 from elsewhere:
	fnBank01RTL
	// Overworld_RevealSecret: X = tilemap offset, 16-bit A/X/Y; looks the position up in the area's hidden items and
	// sets the low byte of $0B9C to the item's secret index (0 if none, $FF for holes and stairs). Ends with RTS, so it
	// is called through fnBank1BRTL:
	fnOverworldRevealSecret
	// an RTL instruction in bank $1B (the end of the routine before HandleItemTileAction_Overworld):
	fnBank1BRTL
	// RevealPotItem: A = the pot's tilemap position ($0540), $06 = its tile attribute index, 16-bit A/X/Y; looks the
	// pot up in the room's pot items, sets the low byte of $0B9C to the item's secret index and marks it taken in
	// $7EF580 (except keys), or replaces the pot's replacement tiles with a hole or a switch. Ends with RTS, so it is
	// called through fnBank01RTL:
	fnRevealPotItem
	// Sprite_SpawnThrowableTerrain_silently: A = thrown object type, $00/$02 = X/Y, 8-bit A/X/Y; spawns the carried
	// object sprite ($EC) in slot X (X = $FF if none is free) and spawns the secret in $0B9C under it like the game
	// does when an object is lifted (Overworld_SubstituteAlternateSecret, Sprite_SpawnSecret). JSL, RTL:
	fnSpawnThrowableTerrainSilently
	// Underworld_LightTorch: $0333 = $C0 + torch index, 8-bit A/X/Y; lights the torch if it is not lit, draws it, sets
	// its timer ($04F0+t) to $C0 and may switch to submodule $0A to brighten a dark room. JSL, RTL:
	fnUnderworldLightTorch
	// Overworld_HandleOverlaysAndBombDoors: applies the area's overlay and bombed doors to $7E2000 right after every
	// area load decompressed the area's tilemap, before anything is drawn from it; 16-bit A/X/Y. The patch hooks its
	// first instructions (map16StageHookExpected) to apply staged remote map16 changes (see emitMap16StageHook):
	fnOverworldHandleOverlays
	// UpdateTilemapWithCommonObject: $00/$02 = X/Y, Y = common object index * 2, 8-bit A/X/Y; replaces the 16x16 tile
	// at X/Y in $7E2000 and its attributes in $7F2000 and queues a VRAM upload, like a flying floor tile (object 6)
	// erasing its floor tile. JSL, RTL:
	fnUpdateTilemapWithCommonObject
	// RoomTag_GetHeartForPrize's spawn_prize: spawns the dungeon's prize (ancilla $29) and deletes the room tag in slot
	// $0E; 8-bit A/X/Y. Randomizers hook the spawn itself but keep this entry point. Ends with RTS, so it is called
	// through fnBank01RTL:
	fnRoomTagSpawnPrize
	// DeleteRupeeTile: $00/$02 = Y/X of a rupee of a rupee floor, 8-bit A; replaces its two tiles and their attributes,
	// queues a VRAM stripe and sets $0403 bit $10, without giving the rupees. JSL, RTL, returns with 8-bit registers.
	// The patch hooks its end (see syncrupees.go):
	fnDeleteRupeeTile
)

func (g *Game) isVTRandomizer() bool {
	return isVTRandomizerROM(g.rom)
}

// isVTRandomizerROM reports whether a ROM is made by one of the randomizers built on the VT randomizer's base patch
// (z3randomizer): by its title (isVTRandomizerTitle), or by the marks the Door Randomizer's base patch leaves in the ROM
// whatever the title, which the Overworld Randomizer (built on it) and sites like avianart.games change, e.g.
// "ORAVT_1_1_0bxpcyNmN" for an Overworld and Door Randomizer seed from avianart; see romDoorRandomizerVersion.
func isVTRandomizerROM(rom *snes.ROM) bool {
	if isVTRandomizerTitle(rom.Header.Title[:]) {
		return true
	}
	_, ok := romDoorRandomizerVersion(rom)
	return ok
}

// isVTRandomizerTitle reports whether a ROM title is one of the randomizers built on the VT randomizer's base patch
// (z3randomizer), as alttpo's ROMMapping detect() recognizes them: ALTTPR "VT <seed>", and "XXnnn_..." for the
// Entrance, Door and Overworld Randomizers (ER, DR, OR), Archipelago (AP) and Berserker MultiWorld (BM, BD) e.g.
// "ER101_1_1_288795599". These all let the Y button swap the item in the bow, boomerang, mushroom and flute slots
// ($7EF340, $7EF341, $7EF344, $7EF34C) among the items $7EF38C and $7EF38E track, so those slots must not sync as
// in the vanilla game: the highest value would win and undo the local player's choice of e.g. shovel over flute.
func isVTRandomizerTitle(title []byte) bool {
	if len(title) >= 3 && string(title[0:3]) == "VT " {
		return true
	}
	if len(title) < 6 || title[5] != '_' {
		return false
	}
	switch string(title[0:2]) {
	case "ER", "DR", "OR", "AP", "BM", "BD":
		return true
	}
	return false
}

const (
	// romDoorRandomizerMark is where the Door Randomizer's base patch puts "DR" ($A7:8000, doorrando.asm), followed by
	// DRMode; the Overworld Randomizer's puts "OR" at $AA:8000 (owrando.asm):
	romDoorRandomizerMark = 0x138000
	// romDoorRandomizerVersionAddr is where the Door Randomizer (since March 2023) writes its version, e.g. "1.5.10-u"
	// (DRVersionInfo at $A7:8010, 16 bytes):
	romDoorRandomizerVersionAddr = 0x138010
)

// romDoorRandomizerVersion returns the version the Door Randomizer wrote in a ROM it made, e.g. "1.5.10-u", or "" for a
// version before March 2023 that didn't write one; ok is false for a ROM the Door Randomizer didn't make.
func romDoorRandomizerVersion(rom *snes.ROM) (version string, ok bool) {
	c := rom.Contents
	if len(c) < romDoorRandomizerVersionAddr+0x10 {
		return
	}
	switch string(rom.Header.Title[:]) {
	case "THE LEGEND OF ZELDA  ", "ZELDANODENSETSU      ":
		// an expanded vanilla ROM repeats its first MiB here:
		return
	}
	if c[romDoorRandomizerMark] != 'D' || c[romDoorRandomizerMark+1] != 'R' {
		return
	}
	return romVersionString(c[romDoorRandomizerVersionAddr : romDoorRandomizerVersionAddr+0x10]), true
}

// describeROM says which game o2 takes a ROM for, e.g. "Door Randomizer 1.5.10-u (Overworld Randomizer 0.8.0.4-u)"; it
// is not recognized when neither its title nor the marks a randomizer leaves in it are ones o2 knows, and o2 then syncs
// it as the vanilla game, or as a randomizer if only the title looked like one.
func describeROM(rom *snes.ROM) (description string, recognized bool) {
	title := rom.Header.Title[:]
	if version, ok := romDoorRandomizerVersion(rom); ok {
		if version == "" {
			version = "before 1.3"
		}
		description = "Door Randomizer " + version
		if c := rom.Contents; len(c) >= 0x150020 && c[0x150000] == 'O' && c[0x150001] == 'R' {
			description += " (Overworld Randomizer " + romVersionString(c[0x150010:0x150020]) + ")"
		}
		return description, true
	}
	switch string(title) {
	case "THE LEGEND OF ZELDA  ":
		return "the vanilla USA game", true
	case "ZELDANODENSETSU      ":
		return "the vanilla Japanese game", true
	}
	if isVTRandomizerTitle(title) {
		if string(title[0:3]) == "VT " {
			return "ALTTPR (VT randomizer)", true
		}
		return fmt.Sprintf("%s randomizer", title[0:2]), true
	}
	if isVTRandomizerROM(rom) {
		return "VT randomizer", true
	}
	return "the vanilla game", false
}

// romInvertedMode is z3randomizer's InvertedMode ($B0:804A): 1 for an inverted seed, whose light and dark worlds are
// swapped (inverted.asm, invertedmaps.asm):
const romInvertedMode = 0x18004A

// isInvertedROM reports whether a randomizer ROM is an inverted seed.
func isInvertedROM(rom *snes.ROM) bool {
	return isVTRandomizerROM(rom) && len(rom.Contents) > romInvertedMode && rom.Contents[romInvertedMode] == 0x01
}

// pyramidHoleArea is the area where Overworld_CreatePyramidHole opens the hole: the pyramid ($5B), or Hyrule Castle
// ($1B) in an inverted seed.
func (g *Game) pyramidHoleArea() uint16 {
	if isInvertedROM(g.rom) {
		return 0x1B
	}
	return 0x5B
}

// romVersionString returns the printable start of a version string from the ROM, e.g. "0.8.0.4-u":
func romVersionString(v []byte) string {
	n := 0
	for n < len(v) && v[n] >= 0x20 && v[n] < 0x7F {
		n++
	}
	return string(v[:n])
}

// unrecognizedROMWarning returns the warning to show the player about a ROM o2 doesn't recognize, or "":
func unrecognizedROMWarning(rom *snes.ROM) string {
	description, recognized := describeROM(rom)
	if recognized {
		return ""
	}
	return fmt.Sprintf(
		"warning: o2 does not recognize the ROM title %q; it treats it as %s, so the ROM's features may not be detected properly and it may not sync correctly",
		strings.TrimRight(string(rom.Header.Title[:]), "\x00 "),
		description,
	)
}

func (g *Game) fillRomFunctions() {
	fillRomFunctions(g.rom, g.romFunctions)
}

// fillRomFunctions fills fns with the addresses of the functions in the ROM's version of the game; used by both the
// Game and the Patcher.
func fillRomFunctions(rom *snes.ROM, fns map[romFunction]uint32) {
	romVersion := rom.Header.MaskROMVersion
	if rom.Header.DestinationCode == snes.RegionNorthAmerica && romVersion == 0 {
		fillRomUS10(fns)
	} else if rom.Header.DestinationCode == snes.RegionJapan && romVersion == 0 {
		fillRomJP10(fns)
	} else {
		fillRomJP10(fns)
		log.Printf("unsupported %s 1.%d ROM version; assuming JP 1.0", snes.RegionNames[rom.Header.DestinationCode], romVersion)
	}
}

func fillRomUS10(fns map[romFunction]uint32) {
	// USA 1.0
	fns[fnUpdatePaletteArmorGloves] = 0x1BEDF9
	fns[fnUpdatePaletteSword] = 0x1BED03
	fns[fnUpdatePaletteShield] = 0x1BED29
	fns[fnDecompGfxSword] = 0x00D2C8
	fns[fnDecompGfxShield] = 0x00D308
	fns[fnLoadSpriteGfx] = 0x00FC62
	fns[fnOverworldFinishMirrorWarp] = 0x02B260
	fns[fnOverworldCreatePyramidHole] = 0x1BC2A7
	fns[fnOverworldAlterWeathervane] = 0x1BC21D
	fns[fnOverworldOpenGargoylesDomain] = 0x1BC264
	fns[fnSkullWoodsFire] = 0x099C4F
	fns[fnResetSpriteProperties] = 0x0DB871
	fns[fnToggleStarTileGraphics] = 0x00FDA7
	fns[fnOverworldDrawMap16Persist] = 0x1BC97C
	fns[fnRoomDraw16x16Single] = 0x01D828
	fns[fnBank01RTL] = 0x01D827 // PushBlock_Handler's RTL, right before RoomDraw_16x16Single
	fns[fnOverworldRevealSecret] = 0x1BC8A4
	fns[fnBank1BRTL] = 0x1BBD79
	fns[fnRevealPotItem] = 0x01E6B2
	fns[fnSpawnThrowableTerrainSilently] = 0x068156
	fns[fnUnderworldLightTorch] = 0x01F3EC
	fns[fnOverworldHandleOverlays] = 0x02EF29
	fns[fnUpdateTilemapWithCommonObject] = 0x01E7A9
	fns[fnRoomTagSpawnPrize] = 0x01C731
	fns[fnDeleteRupeeTile] = 0x01E8BD
}

func fillRomJP10(fns map[romFunction]uint32) {
	// JP 1.0
	fns[fnUpdatePaletteArmorGloves] = 0x1BEDF9
	fns[fnUpdatePaletteSword] = 0x1BED03
	fns[fnUpdatePaletteShield] = 0x1BED29
	fns[fnDecompGfxSword] = 0x00D308
	fns[fnDecompGfxShield] = 0x00D348
	fns[fnLoadSpriteGfx] = 0x00FC62
	fns[fnOverworldFinishMirrorWarp] = 0x02B186
	fns[fnOverworldCreatePyramidHole] = 0x1BC2A7
	fns[fnOverworldAlterWeathervane] = 0x1BC21D
	fns[fnOverworldOpenGargoylesDomain] = 0x1BC264
	fns[fnSkullWoodsFire] = 0x099C3B
	fns[fnResetSpriteProperties] = 0x0DB871
	fns[fnToggleStarTileGraphics] = 0x00FDA7
	fns[fnOverworldDrawMap16Persist] = 0x1BC97C
	fns[fnRoomDraw16x16Single] = 0x01D826
	fns[fnBank01RTL] = 0x01D825 // PushBlock_Handler's RTL, right before RoomDraw_16x16Single
	fns[fnOverworldRevealSecret] = 0x1BC8A4
	fns[fnBank1BRTL] = 0x1BBD79
	fns[fnRevealPotItem] = 0x01E6B0
	fns[fnSpawnThrowableTerrainSilently] = 0x068156
	fns[fnUnderworldLightTorch] = 0x01F3EA
	fns[fnOverworldHandleOverlays] = 0x02EC8D
	fns[fnUpdateTilemapWithCommonObject] = 0x01E7A7
	fns[fnRoomTagSpawnPrize] = 0x01C731
	fns[fnDeleteRupeeTile] = 0x01E8BB
}
