package spectate

import (
	"o2/games/alttp/underworldmap"
	"time"
)

// The HUD: the game's top of the screen, which it draws on BG3 (Mode 1 with BG3's priority tiles in front of
// everything) from a tilemap buffer at $7EC700 that NMI uploads to BG3's tilemap at word $6040, its third row. Views
// build that buffer with the ROM's own RebuildHUD in the menus' emulator (underworldmap.Menus.HUD), from the player's
// save data, their selected item ($0202), their dungeon ($040C) and whether they're indoors, so that a randomizer's HUD
// (z3randomizer's newhud.asm: rupees of 4 digits, the goal's and the dungeon's counters, its own icons) is drawn as it
// is. Until that emulator is made, they build it as the vanilla game's Hud_Rebuild does (zelda3's hud.c, hudTilemap).
// Either is drawn with the HUD's 2bpp chrs and palette from the ROM (Hub.SetHUD). The vanilla HUD shows:
//
//   - the magic meter, half or quarter magic ($7EF36E, $7EF37B);
//   - the selected item's box (the item in $0202 and its level in $7EF340 on; bottles by $7EF34F and $7EF35C on);
//   - the rupees as the game counts them up ($7EF362), bombs ($7EF343), arrows ($7EF377, silver with bow 3 or 4) and
//     keys ($7EF36F, none shown at $FF);
//   - the hearts ($7EF36C and $7EF36D).
//
// Not drawn: randomizers' timers, the floor shown on entering a dungeon, the super bomb's countdown and the hearts'
// refill animation, which are BG3 too. The item menu and dialogs are drawn over it (menus.go).

// HUD graphics: the 2bpp chrs of BG3 from word $7000 on (sheets $6A, $6B and $69, tiles $000-$17F), 16 bytes each,
// and the HUD's 8 palettes of 4 colours (CGRAM $00-$1F).
const (
	HUDChrSize    = 0x180 * 16
	HUDPaletteLen = 32
)

const (
	// hudCols and hudWords are the buffer's width in tiles and the words NMI uploads of it (5 rows and 5 words):
	hudCols  = 32
	hudWords = 165
	hudRows  = (hudWords + hudCols - 1) / hudCols
	// hudTileRow is the BG3 tilemap row the buffer's first row is uploaded to ($6040):
	hudTileRow = 2
	// hudEmpty is the HUD's blank tile:
	hudEmpty = 0x207F
)

// hudGfx are the HUD's chrs and palette.
type hudGfx struct {
	chr []byte
	pal [HUDPaletteLen]uint16
}

// SetHUD sets the HUD's chrs (HUDChrSize bytes) and palette; without it, views draw no HUD.
func (h *Hub) SetHUD(chr []byte, palette [HUDPaletteLen]uint16) {
	h.hud.Store(&hudGfx{chr: chr, pal: palette})
}

// HUDItemOffs is the WRAM offset of the selected item, which watched players send in a WRAM message (MsgWRAM).
const HUDItemOffs = 0x0202

// save data the HUD shows, offsets from $7EF000:
const (
	sramItems            = 0x340 // the items from the bow on, $7EF340 + item - 1
	sramBombs            = 0x343
	sramBottleIndex      = 0x34F
	sramBottles          = 0x35C
	sramRupeesShown      = 0x362
	sramHealthMax        = 0x36C
	sramHealth           = 0x36D
	sramMagic            = 0x36E
	sramKeys             = 0x36F
	sramBombUpgrades     = 0x370
	sramArrowUpgrades    = 0x371
	sramArrows           = 0x377
	sramMagicConsumption = 0x37B
	sramHUDEnd           = 0x37C
)

// hudKey is what the HUD is drawn from: the save data $7EF340-$7EF37B and the selected item.
type hudKey struct {
	sram [sramHUDEnd - sramItems]byte
	item uint8
}

func hudKeyOf(p *PlayerSnapshot) (k hudKey) {
	if len(p.SRAM) >= sramHUDEnd {
		copy(k.sram[:], p.SRAM[sramItems:sramHUDEnd])
	}
	if p.HUDItemValid {
		k.item = p.HUDItem
	}
	return
}

func (k *hudKey) at(o int) uint8 { return k.sram[o-sramItems] }

func hudXY(x, y int) int { return x + y*hudCols }

var (
	hudEmptyIcon = [4]uint16{0x20F5, 0x20F5, 0x20F5, 0x20F5}

	hudItemBottles = [][4]uint16{
		{0x20F5, 0x20F5, 0x20F5, 0x20F5},
		{0x2044, 0x2045, 0x2046, 0x2047},
		{0x2837, 0x2838, 0x2CC3, 0x2CD3},
		{0x24D2, 0x64D2, 0x24E2, 0x24E3},
		{0x3CD2, 0x7CD2, 0x3CE2, 0x3CE3},
		{0x2CD2, 0x6CD2, 0x2CE2, 0x2CE3},
		{0x2855, 0x6855, 0x2C57, 0x2C5A},
		{0x2837, 0x2838, 0x2839, 0x283A},
		{0x2837, 0x2838, 0x2839, 0x283A},
	}

	// hudItemIcons are the icons of the items $0202 selects (1 the bow ... 20 the mirror) by their level in the save
	// data, as kHudItemBoxGfxPtrs has them; the bottle's (16) are hudItemBottles:
	hudItemIcons = [20][][4]uint16{
		{hudEmptyIcon, {0x28BA, 0x28E9, 0x28E8, 0x28CB}, {0x28BA, 0x284A, 0x2849, 0x28CB}, {0x28BA, 0x28E9, 0x28E8, 0x28CB}, {0x28BA, 0x28BB, 0x24CA, 0x28CB}},
		{hudEmptyIcon, {0x2CB8, 0x2CB9, 0x2CF5, 0x2CC9}, {0x24B8, 0x24B9, 0x24F5, 0x24C9}},
		{hudEmptyIcon, {0x24F5, 0x24F6, 0x24C0, 0x24F5}},
		{hudEmptyIcon, {0x2CB2, 0x2CB3, 0x2CC2, 0x6CC2}},
		{hudEmptyIcon, {0x2444, 0x2445, 0x2446, 0x2447}, {0x203B, 0x203C, 0x203D, 0x203E}},
		{hudEmptyIcon, {0x24B0, 0x24B1, 0x24C0, 0x24C1}},
		{hudEmptyIcon, {0x2CB0, 0x2CBE, 0x2CC0, 0x2CC1}},
		{hudEmptyIcon, {0x287D, 0x287E, 0xE87E, 0xE87D}},
		{hudEmptyIcon, {0x2876, 0x2877, 0xE877, 0xE876}},
		{hudEmptyIcon, {0x2866, 0x2867, 0xE867, 0xE866}},
		{hudEmptyIcon, {0x24BC, 0x24BD, 0x24CC, 0x24CD}},
		{hudEmptyIcon, {0x20B6, 0x20B7, 0x20C6, 0x20C7}},
		{hudEmptyIcon, {0x20D0, 0x20D1, 0x20E0, 0x20E1}, {0x2CD4, 0x2CD5, 0x2CE4, 0x2CE5}, {0x2CD4, 0x2CD5, 0x2CE4, 0x2CE5}},
		{hudEmptyIcon, {0x3C40, 0x3C41, 0x2842, 0x3C43}},
		{hudEmptyIcon, {0x3CA5, 0x3CA6, 0x3CD8, 0x3CD9}},
		hudItemBottles,
		{hudEmptyIcon, {0x24DC, 0x24DD, 0x24EC, 0x24ED}},
		{hudEmptyIcon, {0x2CDC, 0x2CDD, 0x2CEC, 0x2CED}},
		{hudEmptyIcon, {0x24B4, 0x24B5, 0x24C4, 0x24C5}},
		{hudEmptyIcon, {0x28DE, 0x28DF, 0x28EE, 0x28EF}, {0x2C62, 0x2C63, 0x2C72, 0x2C73}, {0x2886, 0x2887, 0x2888, 0x2889}},
	}

	// hudMagic are the magic meter's 4 tiles, top to bottom, by eighths of the meter:
	hudMagic = [17][4]uint16{
		{0x3CF5, 0x3CF5, 0x3CF5, 0x3CF5},
		{0x3CF5, 0x3CF5, 0x3CF5, 0x3C5F},
		{0x3CF5, 0x3CF5, 0x3CF5, 0x3C4C},
		{0x3CF5, 0x3CF5, 0x3CF5, 0x3C4D},
		{0x3CF5, 0x3CF5, 0x3CF5, 0x3C4E},
		{0x3CF5, 0x3CF5, 0x3C5F, 0x3C5E},
		{0x3CF5, 0x3CF5, 0x3C4C, 0x3C5E},
		{0x3CF5, 0x3CF5, 0x3C4D, 0x3C5E},
		{0x3CF5, 0x3CF5, 0x3C4E, 0x3C5E},
		{0x3CF5, 0x3C5F, 0x3C5E, 0x3C5E},
		{0x3CF5, 0x3C4C, 0x3C5E, 0x3C5E},
		{0x3CF5, 0x3C4D, 0x3C5E, 0x3C5E},
		{0x3CF5, 0x3C4E, 0x3C5E, 0x3C5E},
		{0x3C5F, 0x3C5E, 0x3C5E, 0x3C5E},
		{0x3C4C, 0x3C5E, 0x3C5E, 0x3C5E},
		{0x3C4D, 0x3C5E, 0x3C5E, 0x3C5E},
		{0x3C4E, 0x3C5E, 0x3C5E, 0x3C5E},
	}

	// hudLeft is the magic meter and the item box, 8x6 (the last row's first 5 words):
	hudLeft = [8 * 6]uint16{
		0x207F, 0x207F, 0x2850, 0xA856, 0x2852, 0x285B, 0x285B, 0x285C,
		0x207F, 0x207F, 0x2854, 0x2871, 0x2858, 0x207F, 0x207F, 0x285D,
		0x207F, 0x207F, 0x2854, 0x304E, 0x2858, 0x207F, 0x207F, 0x285D,
		0x207F, 0x207F, 0x2854, 0x305E, 0x2859, 0xA85B, 0xA85B, 0xA85C,
		0x207F, 0x207F, 0x2854, 0x305E, 0x6854, 0x207F, 0x207F, 0x207F,
		0x207F, 0x207F, 0xA850, 0x2856, 0xE850,
	}
	// hudRight is the "-LIFE-" title over the hearts, 12x5:
	hudRight = [12]uint16{0x207F, 0x207F, 0x288B, 0x288F, 0x24AB, 0x24AC, 0x688F, 0x688B, 0x207F, 0x207F, 0x207F, 0x207F}
	// hudInventory are the rupee, bomb, arrow and key icons, a row of 12 from 0 (rupees of 4 digits) or 1:
	hudInventory = [26]uint16{
		0x207F, 0x207F, 0x3CA8, 0x207F, 0x207F, 0x2C88, 0x2C89, 0x207F, 0x20A7, 0x20A9, 0x207F, 0x2871, 0x207F,
		0x207F, 0x207F, 0x207F, 0x207F, 0x207F, 0x207F, 0x207F, 0x207F, 0x207F, 0x207F, 0x207F, 0x207F, 0x207F,
	}
	hudMaxBombs  = [8]uint8{10, 15, 20, 25, 30, 35, 40, 50}
	hudMaxArrows = [8]uint8{30, 35, 40, 45, 50, 55, 60, 70}
)

// hudDigits returns the 4 decimal digits of n as the HUD's digit tiles ($90-$99).
func hudDigits(n int) [4]uint16 {
	return [4]uint16{uint16(n/1000%10) + 0x90, uint16(n/100%10) + 0x90, uint16(n/10%10) + 0x90, uint16(n%10) + 0x90}
}

// hudIcon returns the icon of item i (1-20) as k's save data has it, as Hud_GetIconForItem does with the old-style
// inventory.
func hudIcon(k *hudKey, i int) [4]uint16 {
	if i <= 0 || i > len(hudItemIcons) {
		return hudEmptyIcon
	}
	v := int(k.at(sramItems + i - 1))
	switch i {
	case 4:
		// bombs: an icon if any
		if v != 0 {
			v = 1
		}
	case 16:
		// the bottle selected in the menu:
		v = 0
		if b := int(k.at(sramBottleIndex)); b >= 1 && b <= 4 {
			v = int(k.at(sramBottles + b - 1))
		}
	}
	icons := hudItemIcons[i-1]
	if v >= len(icons) {
		return hudEmptyIcon
	}
	return icons[v]
}

// hudTilemap builds the HUD's tilemap buffer from k as Hud_Rebuild does.
func hudTilemap(k *hudKey) (t [hudRows * hudCols]uint16) {
	for i := range t {
		t[i] = hudEmpty
	}
	for i, w := range hudLeft {
		t[hudXY(i%8, i/8)] = w
	}
	for y := 0; y < 5; y++ {
		for x := 0; x < 12; x++ {
			w := uint16(hudEmpty)
			if y == 0 {
				w = hudRight[x]
			}
			t[hudXY(20+x, y)] = w
		}
	}

	// the hearts, 10 a row, with full ones over the empty ones:
	hearts := func(n int, half, full uint16) {
		for x, y := 0, 1; n > 0; n -= 8 {
			if x >= 10 {
				x, y = 0, y+1
			}
			w := half
			if n >= 5 {
				w = full
			}
			t[hudXY(20+x, y)] = w
			x++
		}
	}
	hearts(int(k.at(sramHealthMax)), 0x24A2, 0x24A2)
	hearts((int(k.at(sramHealth))+3)&^3, 0x24A1, 0x24A0)

	// the magic meter:
	if k.at(sramMagicConsumption) >= 1 {
		t[hudXY(2, 0)], t[hudXY(3, 0)], t[hudXY(4, 0)] = 0x28F7, 0x2851, 0x28FA
	}
	m := (int(k.at(sramMagic)) + 7) >> 3
	if m >= len(hudMagic) {
		m = len(hudMagic) - 1
	}
	for j, w := range hudMagic[m] {
		t[hudXY(3, 1+j)] = w
	}

	// rupees, bombs, arrows and keys:
	rupees := int(k.at(sramRupeesShown)) | int(k.at(sramRupeesShown+1))<<8
	d := hudDigits(rupees)
	invOffs := 0
	if d[0] == 0x90 {
		invOffs = 1
	}
	o := hudXY(8, 0)
	copy(t[o:o+12], hudInventory[invOffs:invOffs+12])
	copy(t[o+hudCols:o+hudCols+12], hudInventory[13+invOffs:13+invOffs+12])
	bow := k.at(sramItems)
	if bow >= 3 {
		// silver arrows:
		t[hudXY(15, 0)], t[hudXY(16, 0)] = 0x2486, 0x2487
	}
	if invOffs == 0 {
		o++
		t[o-1+hudCols] = 0x2400 | d[0]
	}
	row := o + hudCols
	t[row], t[row+1], t[row+2] = 0x2400|d[1], 0x2400|d[2], 0x2400|d[3]
	d = hudDigits(int(k.at(sramBombs)))
	t[row+4], t[row+5] = 0x2400|d[2], 0x2400|d[3]
	d = hudDigits(int(k.at(sramArrows)))
	t[row+7], t[row+8] = 0x2400|d[2], 0x2400|d[3]
	keys := uint16(0x7F)
	if n := k.at(sramKeys); n != 0xFF {
		keys = hudDigits(int(n))[3]
	}
	t[row+10] = 0x2400 | keys
	if keys == 0x7F {
		t[o+10] = 0x247F
	}

	// the selected item's box:
	if k.item != 0 {
		icon := hudIcon(k, int(k.item))
		b := hudXY(5, 1)
		t[b], t[b+1], t[b+hudCols], t[b+hudCols+1] = icon[0], icon[1], icon[2], icon[3]
	}
	// the words past the 165 NMI uploads stay as BG3's tilemap has them, blank:
	for i := hudWords; i < len(t); i++ {
		t[i] = hudEmpty
	}
	return
}

// HUD plane pixels: the palette index (1-31, colour 0 of each palette being transparent) and the tile's priority.
const hudPrio = 0x80

// hudPlane is the HUD drawn as the screen shows it, palette indices with hudPrio, 0 transparent.
type hudPlane [underworldmap.ViewWidth * underworldmap.ViewHeight]uint8

// drawBG3 draws BG3 into the plane: the tilemap t (two screens of 32x32 one above the other, as BG3SC $63 sets it
// up), chr (2bpp, 16 bytes a tile) at the scroll (hofs, vofs). The SNES shows BG line VOFS + n + 1 on screen row n.
func (p *hudPlane) drawBG3(t *[2 * underworldmap.BG3ScreenSize]uint16, chr []byte, hofs, vofs int) {
	clear(p[:])
	for y := 0; y < underworldmap.ViewHeight; y++ {
		by := (vofs + y + 1) & 0x1FF
		row := t[(by>>3)*hudCols:]
		for x := 0; x < underworldmap.ViewWidth; x++ {
			bx := (hofs + x) & 0xFF
			w := row[bx>>3]
			tile := int(w & 0x3FF)
			if tile*16+16 > len(chr) {
				continue
			}
			fy, fx := by&7, bx&7
			if w&0x8000 != 0 {
				fy = 7 - fy
			}
			bit := 7 - fx
			if w&0x4000 != 0 {
				bit = fx
			}
			lo, hi := chr[tile*16+fy*2], chr[tile*16+fy*2+1]
			if c := lo>>bit&1 | (hi>>bit&1)<<1; c != 0 {
				pal := uint8(w>>10&7)<<2 | c
				if w&0x2000 != 0 {
					pal |= hudPrio
				}
				p[y*underworldmap.ViewWidth+x] = pal
			}
		}
	}
}

// bg3Key is what BG3 was last drawn from: the HUD, the item menu, the text box and the scroll.
type bg3Key struct {
	hud        hudKey
	hudROM     *[underworldmap.HUDWords]uint16
	noHUD      bool
	menu       *[underworldmap.BG3ScreenSize]uint16
	text       *underworldmap.TextScreen
	hofs, vofs int
	gfx        *hudGfx
}

// hud draws p's BG3 into the renderer's HUD plane, unless it's the same as last drawn, and returns the plane and the
// palette, or nil without the HUD's graphics. BG3 is the HUD on its first screen, and while p is in one, the item
// menu on its second (scrolled down over the screen) or the text box over the first (see menus.go). noHUD leaves the
// HUD itself out.
func (r *renderer) hud(p *PlayerSnapshot, now time.Time, noHUD bool) (*hudPlane, *[HUDPaletteLen]uint16) {
	g := r.h.hud.Load()
	if g == nil || r.noHUD && !r.menusOnly {
		return nil, nil
	}
	k := bg3Key{noHUD: noHUD || r.noHUD, gfx: g}
	if !k.noHUD {
		if k.hudROM = r.hudFromROM(p); k.hudROM == nil {
			k.hud = hudKeyOf(p)
		}
	}
	k.menu, k.hofs, k.vofs = r.itemMenu(p, now)
	k.text = r.textBox(p, now)
	if r.hudPlane != nil && r.bg3Key == k {
		return r.hudPlane, &g.pal
	}
	if r.hudPlane == nil {
		r.hudPlane = new(hudPlane)
	}
	t := &r.bg3Map
	for i := range t {
		t[i] = hudEmpty
	}
	if !k.noHUD {
		if k.hudROM != nil {
			copy(t[hudTileRow*hudCols:], k.hudROM[:])
		} else {
			h := hudTilemap(&k.hud)
			copy(t[hudTileRow*hudCols:], h[:])
		}
	}
	chr := g.chr
	if k.menu != nil {
		copy(t[underworldmap.BG3ScreenSize:], k.menu[:])
	}
	if ts := k.text; ts != nil {
		for y := ts.Y; y < ts.Y+ts.H; y++ {
			copy(t[y*hudCols+ts.X:y*hudCols+ts.X+ts.W], ts.Tilemap[y*hudCols+ts.X:])
		}
		// the text's tiles after the HUD's:
		if len(r.bg3Chr) != underworldmap.TextChrTile*16+underworldmap.TextChrSize {
			r.bg3Chr = make([]byte, underworldmap.TextChrTile*16+underworldmap.TextChrSize)
		}
		copy(r.bg3Chr, g.chr)
		copy(r.bg3Chr[underworldmap.TextChrTile*16:], ts.Chr[:])
		chr = r.bg3Chr
	}
	r.hudPlane.drawBG3(t, chr, k.hofs, k.vofs)
	r.bg3Key = k
	return r.hudPlane, &g.pal
}

// hudFromROM returns p's HUD as the ROM's own routine builds it (underworldmap.Menus.HUD), or nil while the menus'
// emulator is being made or if the ROM's routine isn't found, when hudTilemap's copy of the vanilla HUD is drawn.
func (r *renderer) hudFromROM(p *PlayerSnapshot) *[underworldmap.HUDWords]uint16 {
	menus := r.h.menus()
	if menus == nil {
		return nil
	}
	st := underworldmap.HUDState{SRAM: p.SRAM, Dungeon: p.Dungeon, Indoors: p.InUnderworld()}
	if p.HUDItemValid {
		st.Item = p.HUDItem
	}
	t, err := menus.HUD(st)
	if err != nil {
		return nil
	}
	return t
}
