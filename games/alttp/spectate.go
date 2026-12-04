package alttp

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"o2/client/protocol05"
	"o2/games"
	"o2/games/alttp/spectate"
	"o2/games/alttp/underworldmap"
	"slices"
	"sync"
	"time"
)

// Spectator mode (see SPECTATOR_PLAN.md).
//
// A spectator joins the group hidden and receive-only (net.go), never uses the SNES (getQueue) and sends nothing the
// players see: sendRaw lets only control packets and fact downloads out, and game broadcasts are dropped. It watches
// the players its views name: it is in each of their sectors, so it receives their sector messages (sprites, room
// state) as the players in the same room do.

// spectateMaxViews is the most views a spectator has, one sector each at most:
const spectateMaxViews = protocol05.MaxSectors

// spectateViews is the set of views, by the name of the player each one shows. It's set from the web UI's goroutines
// and read on the game loop.
type spectateViews struct {
	mu      sync.Mutex
	players []string
	// hub draws the views (see the spectate package); made when the web UI first asks for it:
	hub *spectate.Hub
}

// SpectateHub returns the hub the web server opens views with, making it the first time.
func (g *Game) SpectateHub() *spectate.Hub {
	v := &g.spectate
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.hub == nil {
		rom := g.unpatchedROM
		if rom == nil {
			rom = g.rom.Contents
		}
		v.hub = spectate.NewHub(rom, g.SetSpectatedPlayers)
		if g.unpatchedROM != nil {
			// rooms load with the graphics and palette the underworld map draws them with:
			m := underworldmap.Shared(g.unpatchedROM)
			v.hub.SetRoomEntrances(func(room uint16) (uint8, bool) {
				if r := m.Room(room); r != nil {
					return r.Entrance, true
				}
				return 0, false
			})
		}
		if t, err := g.commonSpriteChrs(); err != nil {
			g.log.Printf("alttp: spectate: no common sprite chrs: %v\n", err)
		} else {
			v.hub.SetCommonChrs(t)
			if b, err := g.gameOverChrs(); err != nil {
				g.log.Printf("alttp: spectate: no game over chrs: %v\n", err)
			} else {
				v.hub.SetGameOverChrs(b)
			}
		}
		if b, err := g.rupeeChrs(); err != nil {
			g.log.Printf("alttp: spectate: no rupee chrs: %v\n", err)
		} else {
			v.hub.SetRupeeChrs(b)
		}
		if g.swordShield.ok {
			v.hub.SetSpriteSheets(g.spriteSheetChrs)
		}
		if tiles, pal, err := g.hudGfx(); err != nil {
			g.log.Printf("alttp: spectate: no HUD graphics: %v\n", err)
		} else {
			v.hub.SetHUD(tiles, pal)
		}
	}
	return v.hub
}

// the sheets of the misc sprites ($40-$7F) the game loads in the underworld, the light world and the dark world
// (LoadCommonSprites with misc_sprites_graphics_index), and of chrs $80-$BF and $C0-$FF everywhere:
var commonSpriteSheets = [3]uint8{0x0A, 0x01, 0x0B}

const (
	commonSheet00 = 0x00
	commonSheet80 = 0x06
	commonSheetC0 = 0x07
)

// commonSpriteChrs builds the chrs $40-$FF of sprite name table 0 as LoadCommonSprites loads them into VRAM, for the
// spectator's views to draw the chrs players send without a tile (shadows, sparkles, dust, carried objects).
func (g *Game) commonSpriteChrs() (t [3][]byte, err error) {
	if !g.swordShield.ok {
		return t, fmt.Errorf("sprite sheet routines not found in ROM")
	}
	sheet := g.plainSpriteSheet
	low80, err := sheet(commonSheet80)
	if err != nil {
		return t, err
	}
	lowC0, err := sheet(commonSheetC0)
	if err != nil {
		return t, err
	}
	// chrs $00-$3F, which LoadDefaultGraphics loads at startup; views only draw the static ones from it (see
	// spectate.IsStaticChr), as NMI_DoUpdates uploads the others every frame:
	first, err := sheet(commonSheet00)
	if err != nil {
		return t, err
	}
	for k, n := range commonSpriteSheets {
		misc, err := sheet(n)
		if err != nil {
			return t, err
		}
		b := make([]byte, spectate.CommonChrSize)
		do3To4(b, first, true)
		do3To4(b[0x40*32:], misc, true)
		do3To4(b[0x80*32:], low80, false)
		do3To4(b[0xC0*32:], lowC0, false)
		t[k] = b
	}
	return t, nil
}

// plainSpriteSheet returns sprite sheet n as the ROM stores the sheets LoadCommonSprites and Graphics_LoadChrHalfSlot
// convert straight from it (0x600 bytes of 3bpp, uncompressed).
func (g *Game) plainSpriteSheet(n uint8) ([]byte, error) {
	ss := &g.swordShield
	b, ok1 := g.romU8(uint32(ss.sheetBank) + uint32(n))
	h, ok2 := g.romU8(uint32(ss.sheetHigh) + uint32(n))
	l, ok3 := g.romU8(uint32(ss.sheetLow) + uint32(n))
	if !(ok1 && ok2 && ok3) {
		return nil, fmt.Errorf("sprite sheet $%02x pointer not in ROM", n)
	}
	src := uint32(b)<<16 | uint32(h)<<8 | uint32(l)
	buf := make([]byte, 0x600)
	for i := range buf {
		v, ok := g.romU8(src)
		if !ok {
			return nil, fmt.Errorf("sprite sheet $%02x data at $%06x not in ROM", n, src)
		}
		buf[i] = v
		if src&0xFFFF == 0xFFFF {
			src = (src&0xFF0000 + 0x010000) | 0x8000
		} else {
			src++
		}
	}
	return buf, nil
}

// gameOverSheet is the sprite sheet whose first half (Graphics_LoadChrHalfSlot's half slot 15) the game over loads
// over chrs $40-$5F for the GAME OVER letters (Death_Func6, until GameOver_Restore0D puts the misc sprites back):
const gameOverSheet = 0x05

// gameOverChrs returns the chrs $40-$5F the game over loads: the first 32 tiles of its sheet, as Do3To4High converts
// them.
func (g *Game) gameOverChrs() ([]byte, error) {
	if !g.swordShield.ok {
		return nil, fmt.Errorf("sprite sheet routines not found in ROM")
	}
	sheet, err := g.plainSpriteSheet(gameOverSheet)
	if err != nil {
		return nil, err
	}
	b := make([]byte, 0x40*32)
	do3To4(b, sheet, true)
	return b[:spectate.GameOverChrCount*32], nil
}

// rupeeSheet is the sprite sheet LoadItemGFXIntoWRAM4BPPBuffer decompresses the rupees' 3 frames from: tiles 0-2
// the top halves, 16-18 the bottom halves.
const rupeeSheet = 0x60

// rupeeChrs builds the rupees' chrs $0B and $1B as LoadItemGFXIntoWRAM4BPPBuffer leaves them at $7EB280 for
// NMI_DoUpdates to cycle through, in the order spectate.SetRupeeChrs takes them.
func (g *Game) rupeeChrs() ([]byte, error) {
	if !g.swordShield.ok {
		return nil, fmt.Errorf("sprite sheet routines not found in ROM")
	}
	sheet, err := g.spriteSheet(rupeeSheet)
	if err != nil {
		return nil, err
	}
	chrs := make([]byte, 0x40*32)
	do3To4(chrs, sheet, true)
	b := make([]byte, 0, spectate.RupeeChrsSize)
	for f := 0; f < 3; f++ {
		b = append(b, chrs[f*32:f*32+32]...)
		b = append(b, chrs[(0x10+f)*32:(0x10+f)*32+32]...)
	}
	return b, nil
}

// spriteSheetChrs returns the 64 chrs of sprite sheet n as LoadSpriteGraphics loads them into OBJ name table 1, for
// the views to draw players' whole OAM tables with (see fulloam.go). It only reads the ROM, so views call it from
// their own goroutines.
func (g *Game) spriteSheetChrs(n uint8) ([]byte, error) {
	sheet, err := g.spriteSheet(n)
	if err != nil {
		return nil, err
	}
	high := false
	switch n {
	case 0x52, 0x53, 0x5A, 0x5B, 0x5C, 0x5E, 0x5F:
		high = true
	}
	b := make([]byte, 0x40*32)
	do3To4(b, sheet, high)
	return b, nil
}

// do3To4 is the game's Do3To4High (high: the 4th bitplane set where a pixel is opaque, palette colours 8-15) or
// Do3To4Low (4th bitplane clear): 64 tiles of a 3bpp sheet (24 bytes each) to 4bpp tiles.
func do3To4(dst, src []byte, high bool) {
	for tile := 0; tile < 64; tile++ {
		s, d := src[tile*24:], dst[tile*32:]
		for row := 0; row < 8; row++ {
			lo, hi, b2 := s[row*2], s[row*2+1], s[16+row]
			d[row*2], d[row*2+1] = lo, hi
			d[16+row*2] = b2
			if high {
				d[16+row*2+1] = lo | hi | b2
			}
		}
	}
}

func (g *Game) spectateHubIfAny() *spectate.Hub {
	v := &g.spectate
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.hub
}

// spectatePublish publishes the players to the views. Called on the game loop after anything a view draws changed.
func (g *Game) spectatePublish(now time.Time) {
	h := g.spectateHubIfAny()
	if h == nil {
		return
	}
	// a world map draws every player's sprites (spectate.MapSprites):
	maps := h.HasMaps()
	if !maps && !h.HasViews() {
		return
	}
	r := &spectate.Roster{Sectors: g.net.sectors, MultiSector: g.net.multiSector}
	if !g.net.spectator && g.local.Index() < 0 {
		// not in a group, so in no sectors: the views show the local player alone
		r.Sectors, r.MultiSector = nil, false
	}
	var watched []*Player
	for _, name := range g.spectatedPlayerNames() {
		if p := g.spectatedPlayer(name); p != nil {
			watched = append(watched, p)
		}
	}
	for i := range g.players {
		p := &g.players[i]
		if p == g.local || p.Index() < 0 || !g.net.info[i].compatible {
			continue
		}
		// a player that went quiet is drawn only where it's watched (its file select), not in others' places:
		if p.Ttl <= 0 && !slices.Contains(watched, p) {
			continue
		}
		s := g.spectateSnap[i]
		// the facts of the players a view may draw, those in a watched player's place:
		var link, follower []byte
		if maps || slices.ContainsFunc(watched, func(w *Player) bool { return locationsEqual(w.Location, p.Location) }) {
			link, follower = g.remoteLinkFact(p, now).data, g.remoteFollowerFact(p, now).data
		} else if s != nil {
			link, follower = s.LinkFact, s.FollowerFact
		}
		g.spectateSnap[i] = spectateSnapshot(s, i, p, link, follower)
		r.Players = append(r.Players, g.spectateSnap[i])
	}
	if self := g.spectateSelf; self != nil && (maps || slices.Contains(watched, self)) {
		r.Players = append(r.Players, g.spectateSelfSnapshot())
	}
	// the other local players, as their own games draw themselves, in place of what this game receives of them:
	for _, name := range g.spectatedPlayerNames() {
		ps := g.peerSelfNamed(name)
		if ps == nil || ps.snap == nil {
			continue
		}
		r.Players = slices.DeleteFunc(r.Players, func(s *spectate.PlayerSnapshot) bool { return s.Name == name })
		r.Players = append(r.Players, ps.snap)
	}
	h.Publish(r)
}

// spectateSelfSnapshot returns the snapshot of spectateSelf, the local player as the others see it, with the facts
// it uploads, which are those others download.
func (g *Game) spectateSelfSnapshot() *spectate.PlayerSnapshot {
	self := g.spectateSelf
	g.facts.init()
	g.buildLocalFacts()
	fact := func(n uint8) []byte {
		if lf := g.facts.local[n]; lf != nil {
			return lf.data
		}
		return nil
	}
	g.spectateSelfSnap = spectateSnapshot(g.spectateSelfSnap, self.Index(), self,
		fact(factLinkGraphics), fact(factFollowerGraphics))
	return g.spectateSelfSnap
}

// spectateSnapshot returns the snapshot of player p (index i) for the views: s, the last one, if p hasn't changed
// since, else a new one.
func spectateSnapshot(s *spectate.PlayerSnapshot, i int, p *Player, link, follower []byte) *spectate.PlayerSnapshot {
	if s != nil && !s.Updated.Before(p.spectateChanged) && s.Name == p.Name() && s.Index == i &&
		len(s.LinkFact) == len(link) && len(s.FollowerFact) == len(follower) {
		return s
	}
	s = &spectate.PlayerSnapshot{
		Index:           i,
		Name:            p.Name(),
		InGame:          !preGameModule(p.Module),
		Module:          uint8(p.Module),
		SubModule:       p.SubModule,
		SubSubModule:    p.SubSubModule,
		Location:        p.Location,
		DungeonEntrance: p.DungeonEntrance,
		Dungeon:         p.Dungeon,
		X:               p.X,
		Y:               p.Y,
		XOffs:           p.XOffs,
		YOffs:           p.YOffs,
		BG1XOffs:        p.BG1XOffs,
		BG1YOffs:        p.BG1YOffs,
		BG3XOffs:        p.BG3XOffs,
		BG3YOffs:        p.BG3YOffs,
		BGOffsValid:     p.BGOffsValid,
		Updated:         p.spectateChanged,
		SRAM:            spectateSRAM(p),
		SpritesAt:       p.Sprites.received,
		SpritesXOffs:    p.Sprites.xoffs,
		SpritesYOffs:    p.Sprites.yoffs,
		Palettes:        p.Sprites.palettes,
		PalMask:         p.Sprites.palMask,
		LinkFact:        link,
		FollowerFact:    follower,
	}
	// sent while in the dungeon, and forgotten as the player enters one (DeserializeLocation):
	if w, ok := p.WRAM[crystalSwitchOffs]; ok && w != nil {
		s.Crystal, s.CrystalValid = uint8(w.Value), true
	}
	// sent with the whole OAM table (fulloam.go):
	if w, ok := p.WRAM[spectate.HUDItemOffs]; ok && w != nil {
		s.HUDItem, s.HUDItemValid = uint8(w.Value), true
	}
	for i := range s.DropSlots {
		if w, ok := p.WRAM[underworldmap.DropSlotsWRAM+uint16(i)]; ok && w != nil {
			s.DropSlots[i] = uint8(w.Value)
		}
	}
	for i := range s.ShopGfx {
		if w, ok := p.WRAM[spectate.ShopGfxKey+uint16(i)]; ok && w != nil {
			s.ShopGfx[i] = w.Value
		}
	}
	if m := p.Menu; m != nil && !m.nameAt.IsZero() {
		// the name, which the save data o2 sends the group leaves out, as the text the player watches shows it:
		o := menuSaveName.offs
		copy(s.SRAM[o:o+uint16(menuSaveName.n)], m.save[o:])
	}
	if m := p.Menu; m != nil {
		s.Menu = &spectate.MenuSnapshot{
			Dungeon: binary.LittleEndian.Uint16(m.wram[0x040C:]), ItemAt: m.itemAt,
			TextAt: m.textAt, NameScroll: binary.LittleEndian.Uint16(m.wram[0x0630:]), FileSelectAt: m.fileSelectAt,
			NameSlot:  binary.LittleEndian.Uint16(m.wram[0x0200:]),
			SaveFiles: append([]byte(nil), m.sram[:]...), SaveFilesAt: m.saveFilesAt,
			TextParent: binary.LittleEndian.Uint16(m.o2[:]),
		}
		copy(s.Menu.Item[:], m.wram[0x0200:])
		copy(s.Menu.Text[:], m.wram[menuTextSpan.offs:])
		if m.alt[0] != 0 {
			alt := m.alt[1:]
			if n := bytes.IndexByte(alt, 0x7F); n >= 0 {
				alt = alt[:n+1]
			}
			s.Menu.TextAlt = bytes.Clone(alt)
		}
		copy(s.Menu.Cursors[:], m.wram[0x00C8:])
		copy(s.Menu.NameEntry[:], m.wram[0x0B10:])
	}
	if t := &p.Torches; t.valid && p.Location&0x010000 != 0 {
		for k, timer := range t.timers {
			if t.owned&(1<<k) != 0 && timer > 0 {
				s.TorchesLit |= 1 << k
			}
		}
		s.TorchesValid = true
	}
	if p.Room.valid {
		s.ShuttersOpen, s.ShuttersRoom, s.ShuttersValid = p.Room.door == 0, p.Room.room, true
	}
	// a timestamp of 0 is the room as it loaded, before the player toggled anything (the overlay the room's tag picks
	// isn't drawn until then):
	if p.Star.valid && p.Star.ts != 0 {
		s.StarOverlay, s.StarSwapped, s.StarRoom, s.StarValid = p.Star.overlay, p.Star.value&1 != 0, p.Star.room, true
	}
	// the sprites with their own tiles (the item held up or rising from a chest) in front of the others:
	s.Sprites = make([]spectate.Sprite, 0, len(p.Sprites.tiled)+len(p.Sprites.list))
	for k := range p.Sprites.tiled {
		s.Sprites = append(s.Sprites, spectate.Sprite{B: p.Sprites.tiled[k].b})
	}
	for k := range p.Sprites.list {
		s.Sprites = append(s.Sprites, spectate.Sprite{B: p.Sprites.list[k].b})
	}
	if len(p.OAM.entries) > 0 || !p.OAM.received.IsZero() {
		s.OAM = make([]spectate.Sprite, len(p.OAM.entries))
		for k, e := range p.OAM.entries {
			s.OAM[k] = spectate.Sprite{B: e}
		}
		s.OAMAt, s.OAMXOffs, s.OAMYOffs, s.OAMSheets = p.OAM.received, p.OAM.xoffs, p.OAM.yoffs, p.OAM.sheets
	}
	for c, b := range p.Sprites.chrs {
		s.Chrs[c] = spectate.Chr{OK: b.ok, Fact: b.fact, Tile: b.tile}
	}
	if len(p.Sprites.tiled) > 0 {
		for c, t := range p.Sprites.tiles {
			if t != nil {
				s.Chrs[c] = spectate.Chr{OK: true, Data: t}
			}
		}
	}
	s.Map16Loc = p.Map16.loc
	for k := 0; k < p.Map16.count && k < map16LogMax; k++ {
		if p.Map16.have[k] {
			e := p.Map16.entries[k]
			s.Map16 = append(s.Map16, spectate.Map16Entry{Pos: e.Pos, Tile: e.Tile})
		}
	}
	s.ManipRoom = p.Manip.room
	for k := 0; k < p.Manip.n; k++ {
		m := &p.Manip.slots[k]
		s.Manip = append(s.Manip, underworldmap.ManipState{
			Type: m.Type, ObjX: m.ObjX, Pos: m.Pos, Revealed: m.Flags&manipFlagRevealed != 0,
			Tiles: m.Tiles, HasTiles: m.Flags&manipFlagTiles != 0,
		})
	}
	return s
}

// spectateSRAM returns a copy of player p's save data with their current room's flags as they are now. The game
// writes a room's flags to the save data when Link leaves it (Dung_SaveDataForCurrentRoom: the chests, keys and boss
// of $0402-$0403 shifted down 4 bits, and the doors opened in the top 4 bits of $0400-$0401), and the room state
// messages carry them meanwhile, so the views load the room with the chests opened, the walls bombed and the doors
// unlocked in it as soon as the player did it.
func spectateSRAM(p *Player) []byte {
	sram := append([]byte(nil), p.SRAM.data[:]...)
	if p.Location&0x010000 == 0 {
		return sram
	}
	room := p.DungeonRoom
	o := int(room) * 2
	if o+2 > underworldmapRoomFlagsSize {
		return sram
	}
	w := binary.LittleEndian.Uint16(sram[o:])
	if p.Room.valid && p.Room.room == room {
		w |= uint16(p.Room.flags) << 4
	}
	if p.Doors.valid && p.Doors.room == room {
		w |= uint16(p.Doors.doors&0xF0) << 8
	}
	binary.LittleEndian.PutUint16(sram[o:], w)
	return sram
}

const underworldmapRoomFlagsSize = underworldmap.RoomFlagsOffs + underworldmap.RoomFlagsSize

// A player's views can show the player itself, drawn the way the other clients' views draw it: from what it sends.
// Each game packet it sends to all players, and each it sends to the sector of its place (as the spectators watching
// it are in), is decoded into spectateSelf, a copy of the local player that no game sync reads, with only the
// messages the views draw from (spectateSelfMessages, which change nothing but the player decoded into).

// spectateSelfMessages are the messages decoded into spectateSelf:
var spectateSelfMessages = []MessageType{
	MsgLocation, MsgLocationChanges, MsgSprites, MsgSpriteChrs, MsgSpritePalettes, MsgSRAM, MsgMap16, MsgManip,
	MsgWRAM, MsgRoomState, MsgRoomDoors, MsgSpriteTiles, MsgTorches, MsgOAM, MsgMenuState, MsgStarSwitch,
}

// spectateSelfPlayer returns spectateSelf, making it the first time a view shows the local player, and catching it up
// as players are caught up when one arrives. It keeps the local player's index and name.
func (g *Game) spectateSelfPlayer() *Player {
	p := g.spectateSelf
	if p == nil {
		p = &Player{shadow: true, PlayerColor: 0x12ef}
		p.SRAM.data = new([0x500]byte)
		p.SRAM.fresh = new([0x500]bool)
		p.Pots.data = new([potTablesSize]byte)
		p.Pots.fresh = new([potTablesSize]bool)
		g.spectateSelf, g.spectateSelfSnap = p, nil
		// what is sent only when it changes or now and then, given to it (not sent; see spectateSelfCatchUp):
		g.sendState.catchUp = true
	}
	p.IndexF, p.NameF, p.Team = g.local.Index(), g.local.Name(), g.local.Team
	return p
}

// spectateSelfSent decodes a game packet the local player sends (targets nil: to all players) into spectateSelf while
// a view shows the local player, and drops spectateSelf once none does.
func (g *Game) spectateSelfSent(targets []uint32, data []byte) {
	if g.spectateSelf == nil {
		return
	}
	if !g.spectatesSelf() {
		g.spectateSelf, g.spectateSelfSnap = nil, nil
		g.shareSelf(g.sharedName(), nil)
		return
	}
	p := g.spectateSelfPlayer()
	if targets != nil && (preGameModule(p.Module) || !slices.Contains(targets, broadcastSector(p.Location))) {
		// sent to sectors that the spectators watching it aren't in:
		return
	}
	if g.spectateSelfTable == nil {
		g.spectateSelfTable = make(map[MessageType]DeserializeFunc)
		for _, t := range spectateSelfMessages {
			g.spectateSelfTable[t] = g.deserTable[t]
		}
	}
	if err := g.deserializeWith(g.spectateSelfTable, data, p); err != nil {
		g.log.Printf("alttp: spectate: own packet: %v\n", err)
	}
	p.spectateChanged = time.Now()
	g.spectateSelfDirty = true
}

// spectateSelfCatchUp gives spectateSelf, when a view starts showing the local player, what the others have of it
// but o2 sends only when it changes or now and then: its location, its save data, the room's state, the map16 log and
// its sprite palettes, as the game sends them (with the same sync settings), decoded straight into spectateSelf. None
// of it is sent: watching oneself costs no bandwidth. Called from sendPackets.
func (g *Game) spectateSelfCatchUp() {
	if g.spectateSelf == nil || !g.spectatesSelf() {
		return
	}
	local := g.local
	m := g.makeBroadcastMessage()
	add := func(f func(w io.Writer) error) {
		if err := m.add(f); err != nil {
			g.log.Printf("alttp: spectate: own catch-up: %v\n", err)
		}
	}
	add(func(w io.Writer) error { return g.SerializeLocation(local, w) })
	if g.syncing {
		sram := func(ranges [][2]uint16) {
			for _, r := range ranges {
				add(func(w io.Writer) error { return g.SerializeSRAM(local, w, r[0], r[1]) })
			}
		}
		sram(g.itemSRAMRanges())
		if g.SyncUnderworld {
			sram([][2]uint16{{0x000, 0x250}})
		}
		if g.SyncOverworld {
			sram([][2]uint16{{0x280, 0x340}})
		}
		if g.SyncUnderworldLocal && g.crystalSwitch.valid {
			add(g.SerializeCrystalSwitch)
		}
		if g.SyncUnderworldLocal && g.manip.valid && (local.Module == 0x07 || local.Module == 0x0E) {
			add(g.SerializeManip)
		}
		if local.Module == 0x07 {
			if g.SyncTorches && g.torches.valid && g.torches.n > 0 {
				add(g.SerializeTorches)
			}
			if g.SyncUnderworldLocal {
				add(g.SerializeRoomState)
				add(g.SerializeRoomDoors)
			}
		}
		if mp := &g.map16; g.SyncOverworldLocal && mp.valid {
			for start := 0; start < mp.count; start += map16ChunkMax {
				end := min(start+map16ChunkMax, mp.count)
				add(func(w io.Writer) error { return g.SerializeMap16(w, start, end) })
			}
		}
	}
	// the palettes the others were sent:
	add(func(w io.Writer) error { return g.SerializeSpritePalettes(w, g.sendState.paletteSent) })
	g.spectateSelfSent(nil, m.Bytes())
}

// spectatesSelf reports whether a view shows the local player, connected to the server or not: one of this game's
// or of another local player's game (see local peers below).
func (g *Game) spectatesSelf() bool {
	if !g.canSpectateSelf() {
		g.shareSelf("", nil)
		return false
	}
	name := g.local.Name()
	if ps := g.peerShared.Load(); ps == nil || ps.name != name {
		g.shareSelf(name, nil)
	}
	return slices.Contains(g.spectatedPlayerNames(), name) || g.watchedByPeer(name) || g.spectateMaps()
}

// spectateMaps reports whether a world map draws the players' sprites (spectate.MapSprites), which draws the local
// player as the views do, from spectateSelf.
func (g *Game) spectateMaps() bool {
	h := g.spectateHubIfAny()
	return h != nil && h.HasMaps()
}

// canSpectateSelf reports whether a view can show the local player: a player (not a spectator) with a name, whether
// or not it is in a group.
func (g *Game) canSpectateSelf() bool {
	return !g.net.spectator && !g.spectating() && g.local.Name() != ""
}

// spectateSelfFlush publishes the players to the views if spectateSelf changed. Called after a frame's packets went
// out.
func (g *Game) spectateSelfFlush() {
	if g.spectateSelfDirty {
		g.spectateSelfDirty = false
		if g.spectateSelf != nil && g.spectatesSelf() {
			g.shareSelf(g.local.Name(), g.spectateSelfSnapshot())
		}
		g.spectatePublish(time.Now())
	}
}

// Local peers: o2 runs a game for each of its local players (one per SNES), and whichever game serves the Spectate
// views draws every local player the same way, from what that player's own game sends, as it draws its own local
// player (spectateSelf): the OAM table and the menus included, without the server's watching. A game shares its
// local player's name and the snapshot of its spectateSelf (peerShared) while the views of any local game show it,
// and wakes the games whose views show it (peerKick) when the snapshot changes. The views' game doesn't ask the
// server to watch the other local players (watchedIndexes).

// peerSelf is what a game shares of its local player with the other local games: its name, and the snapshot of its
// spectateSelf while one is made, else nil. It is never changed once shared.
type peerSelf struct {
	name string
	snap *spectate.PlayerSnapshot
}

// ProvideLocalPeers gives the game the games of all of o2's local players (games.LocalPeersUser).
func (g *Game) ProvideLocalPeers(peers func() []games.Game) {
	g.localPeers = peers
}

// peers returns the games of the other local players.
func (g *Game) peers() []*Game {
	if g.localPeers == nil {
		return nil
	}
	var ps []*Game
	for _, o := range g.localPeers() {
		if p, ok := o.(*Game); ok && p != g {
			ps = append(ps, p)
		}
	}
	return ps
}

// sharedName returns the name of the local player as shared with the other local games, or "".
func (g *Game) sharedName() string {
	if ps := g.peerShared.Load(); ps != nil {
		return ps.name
	}
	return ""
}

// shareSelf shares the local player's name and spectateSelf's snapshot (nil: none) with the other local games, and
// wakes those whose views show the player when the snapshot changed.
func (g *Game) shareSelf(name string, snap *spectate.PlayerSnapshot) {
	old := g.peerShared.Load()
	if old != nil && old.name == name && old.snap == snap || old == nil && name == "" {
		return
	}
	g.peerShared.Store(&peerSelf{name: name, snap: snap})
	if old != nil && old.snap != nil && old.name != name {
		g.kickPeers(old.name)
	}
	if snap != nil || old != nil && old.snap != nil {
		g.kickPeers(name)
	}
}

// kickPeers wakes the other local games whose views show the player named name to publish their views.
func (g *Game) kickPeers(name string) {
	if name == "" {
		return
	}
	for _, p := range g.peers() {
		if slices.Contains(p.spectatedPlayerNames(), name) {
			select {
			case p.peerKick <- struct{}{}:
			default:
			}
		}
	}
}

// watchedByPeer reports whether another local game's views show the local player, named name.
func (g *Game) watchedByPeer(name string) bool {
	for _, p := range g.peers() {
		if slices.Contains(p.spectatedPlayerNames(), name) {
			return true
		}
	}
	return false
}

// peerSelfNamed returns what another local game shares of its local player named name, or nil when no other local
// player is named that.
func (g *Game) peerSelfNamed(name string) *peerSelf {
	if name == "" {
		return nil
	}
	for _, p := range g.peers() {
		if ps := p.peerShared.Load(); ps != nil && ps.name == name {
			return ps
		}
	}
	return nil
}

// SetSpectatedPlayers sets the players the spectator's views show, by name (at most spectateMaxViews; the same player
// may be named twice). The sector set follows on the next tick.
func (g *Game) SetSpectatedPlayers(names []string) {
	if len(names) > spectateMaxViews {
		names = names[:spectateMaxViews]
	}
	v := &g.spectate
	v.mu.Lock()
	v.players = append([]string(nil), names...)
	v.mu.Unlock()
}

// spectatedPlayerNames returns the names of the players the views show.
func (g *Game) spectatedPlayerNames() []string {
	v := &g.spectate
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]string(nil), v.players...)
}

// spectatedPlayer returns the player of the group named name, or nil; for the local player, spectateSelf. Views are
// bound by name, so a player that rejoins under another index is found again.
func (g *Game) spectatedPlayer(name string) *Player {
	if g.canSpectateSelf() && name == g.local.Name() {
		return g.spectateSelfPlayer()
	}
	for i := range g.players {
		p := &g.players[i]
		if p.Name() != name || !g.spectatePresent(i) {
			continue
		}
		return p
	}
	return nil
}

// spectatePresent reports whether remote player i can be watched: the server lists it in the group. A player sends
// nothing to the group in the modules that aren't synced (the title, the file select, loading), so its time to live
// runs out there, but it's still in the group, and the views show it (its file select comes to its watchers alone).
func (g *Game) spectatePresent(i int) bool {
	p := &g.players[i]
	if p == g.local || p.Index() < 0 {
		return false
	}
	pi := &g.net.info[i]
	return pi.known && pi.compatible
}

// spectateAway returns the remote players the server lists that the players list leaves out, as they have sent
// nothing for a while (see spectatePresent), for the Spectate page to show too.
func (g *Game) spectateAway() []*Player {
	var away []*Player
	for i := range g.players {
		if p := &g.players[i]; p.Ttl <= 0 && p.Name() != "" && g.spectatePresent(i) {
			away = append(away, p)
		}
	}
	return away
}

// spectatedSectors returns the sectors of the players the views show that are in a game, in the views' order and
// without duplicates: two views of players in the same room share one sector. A spectator's are sorted (see
// localSectors); a player's are cut to what the server takes after its own first.
func (g *Game) spectatedSectors() []uint32 {
	var sectors []uint32
	for _, name := range g.spectatedPlayerNames() {
		p := g.spectatedPlayer(name)
		if p == nil || preGameModule(p.Module) {
			continue
		}
		if s := broadcastSector(p.Location); !slices.Contains(sectors, s) {
			sectors = append(sectors, s)
		}
	}
	if g.net.spectator {
		slices.Sort(sectors)
	}
	return sectors
}

// spectateFetchFacts starts downloading the Link and follower graphics facts of the players the views show and of the
// others in the same rooms or areas, which a view draws too. A fact the same as the one o2 builds from the ROM isn't
// downloaded. Called on the game loop.
func (g *Game) spectateFetchFacts(now time.Time) {
	var watched []*Player
	for _, name := range g.spectatedPlayerNames() {
		if p := g.spectatedPlayer(name); p != nil {
			watched = append(watched, p)
		}
	}
	// a world map draws every player (spectate.MapSprites):
	maps := g.spectateMaps()
	if len(watched) == 0 && !maps {
		return
	}
	for i := range g.players {
		p := &g.players[i]
		if p.Index() < 0 || p.Ttl <= 0 || !g.net.info[i].compatible {
			continue
		}
		if !maps && !slices.ContainsFunc(watched, func(w *Player) bool { return locationsEqual(w.Location, p.Location) }) {
			continue
		}
		g.remoteLinkFact(p, now)
		g.remoteFollowerFact(p, now)
	}
}

// detachLocal takes the local player out of the players array when it becomes a spectator, so that the index it had
// is free for the player the server gives it next.
func (g *Game) detachLocal() {
	idx := g.local.Index()
	if idx < 0 || idx >= MaxPlayers || g.local != &g.players[idx] {
		return
	}
	local := new(Player)
	*local = *g.local
	local.IndexF = -1
	g.players[idx] = Player{IndexF: -1, PlayerColor: 0x12ef}
	g.players[idx].SRAM.data = new([0x500]byte)
	g.players[idx].SRAM.fresh = new([0x500]bool)
	g.players[idx].Pots.data = new([potTablesSize]byte)
	g.players[idx].Pots.fresh = new([potTablesSize]bool)
	g.local = local
	g.activePlayersClean = false
	g.shouldUpdatePlayersList = true
}
