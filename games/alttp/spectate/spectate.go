// Package spectate draws what the players of a group see, for a spectator (see SPECTATOR_PLAN.md): each view shows
// one player's room or area, under their camera, at 60 frames a second, to a websocket of its own.
//
// The game loop publishes an immutable Roster of PlayerSnapshots whenever a player's state changes (Hub.Publish).
// Views render from the latest roster on goroutines of their own and never touch the game's state, so they don't
// contend with the game loop or with each other. Scenes come from an underworldmap.Loader shared by all views.
package spectate

import (
	"errors"
	"log"
	"o2/games/alttp/underworldmap"
	"sync"
	"sync/atomic"
	"time"
)

// MaxViews is the most views at once: a spectator can be in 8 sectors.
const MaxViews = 8

// PlayerSnapshot is what views draw of a player, copied by the game loop.
type PlayerSnapshot struct {
	Index int
	Name  string
	// InGame is false before a game is loaded (file select and the like):
	InGame                          bool
	Module, SubModule, SubSubModule uint8
	Location                        uint32
	DungeonEntrance                 uint16
	// Dungeon is the player's dungeon ($040C; $FF outside), which the HUD's dungeon counters show:
	Dungeon      uint16
	X, Y         uint16
	XOffs, YOffs int16
	// BG1's scroll offsets and BG3's, if the player sends them (BGOffsValid), in the same coordinates as XOffs and
	// YOffs, BG2's:
	BG1XOffs, BG1YOffs int16
	BG3XOffs, BG3YOffs int16
	BGOffsValid        bool
	// Crystal is the dungeon's crystal switch state ($7EC172; bit 0 swaps which pegs are raised), if CrystalValid:
	Crystal      uint8
	CrystalValid bool
	// ShuttersOpen is whether the shutters (trap doors) of ShuttersRoom are open ($0468 = 0), if ShuttersValid: the
	// game resets them as rooms load, so they come from the player's room state message for the room they're in:
	ShuttersOpen  bool
	ShuttersRoom  uint16
	ShuttersValid bool
	// StarOverlay ($04BA) and StarSwapped ($04BC = 1) are the holes star tiles and floor switches opened or closed in
	// StarRoom and whether its star tiles' chrs are swapped, if StarValid (see underworldmap.Scene.Holes):
	StarOverlay uint8
	StarSwapped bool
	StarRoom    uint16
	StarValid   bool
	// TorchesLit are the torches the player lit in their room that are burning (bit t for torch t; see synctorches.go),
	// if TorchesValid:
	TorchesLit   uint16
	TorchesValid bool
	// HUDItem is the item the player selected ($0202), which the HUD shows, if HUDItemValid: watched o2 players send
	// it with their whole OAM table:
	HUDItem      uint8
	HUDItemValid bool
	// Updated is when the game loop last changed the player:
	Updated time.Time
	// SRAM is the player's save data from $7EF000, as far as they sent it (room and area flags, progress), with their
	// current room's flags as they are now: the game saves a room's chests, keys and opened doors when Link leaves it,
	// so those of the room they're in come from their room state messages (see RoomFlags):
	SRAM []byte

	// Sprites is the player's last sprite list in OAM order (front to back), SpritesAt when it arrived, and
	// SpritesXOffs/YOffs the scroll offsets it was drawn with:
	Sprites                    []Sprite
	SpritesAt                  time.Time
	SpritesXOffs, SpritesYOffs int16
	// OAM is the player's whole OAM table as their screen shows it, while the spectator watches them (MsgOAM), OAMAt
	// when it arrived, and OAMXOffs/YOffs the scroll offsets it was drawn with:
	OAM                []Sprite
	OAMAt              time.Time
	OAMXOffs, OAMYOffs int16
	// OAMSheets are the 4 sprite sheets the player's OBJ name table 1 has, which the table's chrs $100-$1FF show:
	OAMSheets [4]uint8
	// DropSlots are the items in a door or overworld randomizer's standing items' graphics slots, sent with the OAM
	// table (underworldmap.DropSlotsWRAM), whose chrs the table's items on the floor show (underworldmap.DropGfx):
	DropSlots [underworldmap.DropSlotsMax]uint8
	// ShopGfx are the graphics a randomizer's shop the player is in uploaded for its items, sent with the OAM table
	// (ShopGfxKey): the sources (ItemGFXStack values), then the VRAM targets, 0 for none (underworldmap/shopgfx.go):
	ShopGfx [2 * underworldmap.ShopItemsMax]uint16
	// Chrs are the bindings of chrs $00-$3F to fact tiles, Palettes the player's sprite palettes (those in PalMask
	// received), and LinkFact and FollowerFact the facts' contents, nil until downloaded:
	Chrs         [0x40]Chr
	Palettes     [8][16]uint16
	PalMask      uint8
	LinkFact     []byte
	FollowerFact []byte

	// Menu is the player's item menu, text and file select state, while they're watched (MsgMenuState), or nil:
	Menu *MenuSnapshot

	// Map16Loc is the overworld location of the player's map16 change log, and Map16 its entries in log order;
	// ManipRoom is the room of their manipulable objects, Manip:
	Map16Loc  uint32
	Map16     []Map16Entry
	ManipRoom uint16
	Manip     []underworldmap.ManipState
}

// MenuSnapshot is a watched player's menu state, as their MsgMenuState messages had it (see the game's
// menustate.go): each part's WRAM bytes and when they came (zero: never).
type MenuSnapshot struct {
	// the item menu's $0200-$0207 and the dungeon ($040C):
	Item    [8]byte
	Dungeon uint16
	ItemAt  time.Time
	// the text's $1CD0-$1CF4, and the message a choice was made in (0: none or not known):
	Text       [0x25]byte
	TextParent uint16
	TextAt     time.Time
	// TextAlt is the randomizer's own text the message shows in place of the game's, up to its end ($7F), while its
	// flag is set (see underworldmap.AltText), nil while it isn't:
	TextAlt []byte
	// the file select's cursors ($C8-$CD), the name entry's state ($0B10-$0B16), scroll ($0630) and slot ($0200):
	Cursors      [6]byte
	NameEntry    [7]byte
	NameScroll   uint16
	NameSlot     uint16
	FileSelectAt time.Time
	// SaveFiles are the cart's save slots ($700000, 0x500 bytes each) as far as sent (the parts the file select
	// shows), SaveFilesAt when they came:
	SaveFiles   []byte
	SaveFilesAt time.Time
}

// Map16Entry is an entry of a player's map16 change log: an offset into the area's map16 array and the tile.
type Map16Entry struct {
	Pos, Tile uint16
}

// InUnderworld reports whether the player's location is a room.
func (p *PlayerSnapshot) InUnderworld() bool { return p.Location&0x010000 != 0 }

// Room is the player's room, in the underworld.
func (p *PlayerSnapshot) Room() uint16 { return uint16(p.Location & 0xFFFF) }

// Area is the player's overworld area.
func (p *PlayerSnapshot) Area() uint8 { return uint8(p.Location & 0xFF) }

// Sector is the server sector of the player's location; the same as the game's broadcastSector.
func (p *PlayerSnapshot) Sector() uint32 {
	if p.Location&0x010000 != 0 {
		return p.Location & 0x01FFFF
	}
	return p.Location
}

// Roster is the group's players as the game last published them, and the sectors the spectator is in.
type Roster struct {
	Players []*PlayerSnapshot
	// Sectors are the sectors the spectator joined; MultiSector is whether the server takes more than one:
	Sectors     []uint32
	MultiSector bool
}

// Player returns the player named name, or nil.
func (r *Roster) Player(name string) *PlayerSnapshot {
	if r == nil {
		return nil
	}
	for _, p := range r.Players {
		if p.Name == name {
			return p
		}
	}
	return nil
}

func (r *Roster) inSector(sector uint32) bool {
	for _, s := range r.Sectors {
		if s == sector {
			return true
		}
	}
	return false
}

// Hub is the spectator's views and what they draw from.
type Hub struct {
	rom    []byte
	loader *underworldmap.Loader
	// menusReady is the menus' emulator (see menus.go), made the first time a view needs it:
	menusOnce  sync.Once
	menusReady atomic.Pointer[underworldmap.Menus]
	roster     atomic.Pointer[Roster]
	// common are the common sprite chr tables (CommonUnderworld...), set once:
	common atomic.Pointer[[3][]byte]
	// commonGameOver are common with the game over's chrs $40-$5F (SetGameOverChrs):
	commonGameOver atomic.Pointer[[3][]byte]
	// rupees are the rupees' chrs (RupeeChrsSize), set once:
	rupees atomic.Pointer[[]byte]
	// entrances tells the entrance the map drew a room with, set once:
	entrances atomic.Pointer[func(room uint16) (uint8, bool)]
	// sheets returns a sprite sheet's 64 chrs as name table 1 has them, set once (else the loader's emulator loads
	// them); nameTable1 are the OBJ chrs with 4 of them in name table 1, by the sheets (see objChr):
	sheets      atomic.Pointer[func(n uint8) ([]byte, error)]
	nameTableMu sync.Mutex
	nameTable1  map[[4]uint8][]byte
	// hud is the HUD's graphics (SetHUD), set once:
	hud atomic.Pointer[hudGfx]
	// drops draws the standing items' graphics slots of a door or overworld randomizer (nil for other ROMs), made
	// the first time a view draws a player's whole OAM table:
	dropsOnce sync.Once
	drops     *underworldmap.DropGfx
	// doorLeft and doorRight are the map16 tiles of a wooden door opened as Link enters it (findDoorOpenTiles):
	doorLeft, doorRight uint16

	mu    sync.Mutex
	views [MaxViews + 1]*View
	// maps are the world maps' sprite streams open (see mapsprites.go):
	maps []*MapSprites
	// onViews is told the players the views show whenever that changes, so that the game joins their sectors:
	onViews func(players []string)
}

// NewHub makes the views' hub for rom (the unpatched ROM the players run). onViews is called, without the hub's
// lock, with the names of the players the views show whenever they change.
func NewHub(rom []byte, onViews func(players []string)) *Hub {
	h := &Hub{rom: rom, loader: underworldmap.NewLoader(rom), onViews: onViews}
	h.doorLeft, h.doorRight = findDoorOpenTiles(rom)
	return h
}

// SetCommonChrs sets the common sprite chr tables, CommonChrSize bytes each, by CommonUnderworld, CommonLightWorld
// and CommonDarkWorld.
func (h *Hub) SetCommonChrs(t [3][]byte) { h.common.Store(&t) }

// GameOverChr and GameOverChrCount are the chrs the game over loads over the misc sprites for its letters
// (Graphics_LoadChrHalfSlot's half slot 15, from Death_Func6 to GameOver_Restore0D):
const (
	GameOverChr      = 0x40
	GameOverChrCount = 0x20
)

// SetGameOverChrs sets the chrs $40-$5F the game over loads (GameOverChrCount 4bpp chrs). Call after SetCommonChrs.
func (h *Hub) SetGameOverChrs(b []byte) {
	t := h.common.Load()
	if t == nil || len(b) < GameOverChrCount*32 {
		return
	}
	var g [3][]byte
	for k, c := range t {
		if c == nil {
			continue
		}
		g[k] = append([]byte(nil), c...)
		copy(g[k][GameOverChr*32:], b[:GameOverChrCount*32])
	}
	h.commonGameOver.Store(&g)
}

// gameOverChrs is whether p's game has the game over's chrs in place of the misc sprites': module $12 from the
// submodule that loads them (6, or 10 for a fairy in a bottle, which loads them in 5) until 13 loads the misc
// sprites back.
func gameOverChrs(p *PlayerSnapshot) bool {
	return p.Module == 0x12 && p.SubModule >= 6 && p.SubModule <= 13
}

// SetRupeeChrs sets the 3 frames of the rupees' spinning chrs $0B and $1B, RupeeChrsSize bytes: the top and bottom
// tiles of each frame in turn, 4bpp, as LoadItemGFXIntoWRAM4BPPBuffer leaves them at $7EB280.
func (h *Hub) SetRupeeChrs(b []byte) { h.rupees.Store(&b) }

// rupeeTiles returns the rupees' tiles at game frame n (RupeeTiles), or nil without SetRupeeChrs.
func (h *Hub) rupeeTiles(n int) []byte {
	if b := h.rupees.Load(); b != nil {
		return RupeeTiles(*b, n)
	}
	return nil
}

// SetRoomEntrances sets where views find the entrance a room is loaded through: the one the underworld map drew it
// with (underworldmap.Room.Entrance), whose graphics and palette the map shows the room in. f returns false for a
// room not on the map (yet); views then load it through the player's entrance.
func (h *Hub) SetRoomEntrances(f func(room uint16) (uint8, bool)) { h.entrances.Store(&f) }

// SetSpriteSheets sets where views get the chrs of the sprite sheets players' OBJ name table 1 has (OAMSheets): f
// returns sheet n's 64 chrs, 4bpp, as LoadSpriteGraphics loads them, and is called from the views' goroutines.
func (h *Hub) SetSpriteSheets(f func(n uint8) ([]byte, error)) { h.sheets.Store(&f) }

// maxNameTables is the most name tables 1 the hub keeps; players change sheets as they go:
const maxNameTables = 64

// objChr returns the OBJ chrs $000-$1FF of a screen whose name table 1 has the sprite sheets sheets (views draw name
// table 0 from the common chrs), or nil if the sheets can't be had: from SetSpriteSheets' function, else by the
// game's own routine in the loader's emulator (which waits for a load in progress).
func (h *Hub) objChr(sheets [4]uint8) []byte {
	h.nameTableMu.Lock()
	defer h.nameTableMu.Unlock()
	if b, ok := h.nameTable1[sheets]; ok {
		return b
	}
	var b []byte
	if f := h.sheets.Load(); f != nil {
		b = make([]byte, 0x200*32)
		for k, n := range sheets {
			chrs, err := (*f)(n)
			if err != nil || len(chrs) < 0x40*32 {
				b = nil
				break
			}
			copy(b[(0x100+k*0x40)*32:], chrs[:0x40*32])
		}
	} else if chrs, err := h.loader.ObjChrOf(sheets); err == nil {
		b = chrs
	}
	if h.nameTable1 == nil || len(h.nameTable1) >= maxNameTables {
		h.nameTable1 = make(map[[4]uint8][]byte)
	}
	h.nameTable1[sheets] = b
	return b
}

func (h *Hub) roomEntrance(room uint16) (uint8, bool) {
	if f := h.entrances.Load(); f != nil {
		return (*f)(room)
	}
	return 0, false
}

// ShopGfxKey is the first of the WRAM keys a randomizer's shop's item graphics (PlayerSnapshot.ShopGfx) are sent at:
// keys of their own, not the WRAM they come from (the stacks at underworldmap.ItemGFXStackWRAM).
const ShopGfxKey = 0xCB00

// dropGfx returns what draws the standing items' graphics slots and shops' items, or nil if the ROM has neither.
func (h *Hub) dropGfx() *underworldmap.DropGfx {
	h.dropsOnce.Do(func() {
		_, drops := underworldmap.FindDropGfxTables(h.rom)
		_, shops := underworldmap.FindShopGfxTables(h.rom)
		if !drops && !shops {
			return
		}
		d, err := underworldmap.NewDropGfx(h.rom)
		if err != nil {
			log.Printf("spectate: standing items' graphics: %v\n", err)
			return
		}
		h.drops = d
	})
	return h.drops
}

func (h *Hub) commonChrs(p *PlayerSnapshot) []byte {
	t := h.common.Load()
	if g := h.commonGameOver.Load(); g != nil && gameOverChrs(p) {
		t = g
	}
	if t == nil {
		return nil
	}
	switch {
	case p.InUnderworld():
		return t[CommonUnderworld]
	case p.Area()&0x40 != 0:
		return t[CommonDarkWorld]
	default:
		return t[CommonLightWorld]
	}
}

// Publish replaces the roster the views draw from and wakes them. Called by the game loop.
func (h *Hub) Publish(r *Roster) {
	h.roster.Store(r)
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, v := range h.views {
		if v != nil {
			v.wake()
		}
	}
	for _, m := range h.maps {
		m.wake()
	}
}

// Roster returns the roster last published.
func (h *Hub) Roster() *Roster { return h.roster.Load() }

// HasViews reports whether any view is open, so that the game loop needn't publish otherwise.
func (h *Hub) HasViews() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, v := range h.views {
		if v != nil {
			return true
		}
	}
	return false
}

var (
	ErrBadView  = errors.New("spectate: views are numbered 1 to 8")
	ErrViewOpen = errors.New("spectate: the view is already open")
)

// Open opens view id (1..MaxViews) showing no one yet.
func (h *Hub) Open(id int) (*View, error) {
	if id < 1 || id > MaxViews {
		return nil, ErrBadView
	}
	h.mu.Lock()
	if h.views[id] != nil {
		h.mu.Unlock()
		return nil, ErrViewOpen
	}
	v := newView(h, id)
	h.views[id] = v
	h.mu.Unlock()
	return v, nil
}

func (h *Hub) close(v *View) {
	h.mu.Lock()
	if h.views[v.id] == v {
		h.views[v.id] = nil
	}
	h.mu.Unlock()
	h.viewsChanged()
}

// viewsChanged tells the game the players the views show.
func (h *Hub) viewsChanged() {
	h.mu.Lock()
	var names []string
	for _, v := range h.views {
		if v != nil {
			if n := v.player(); n != "" {
				names = append(names, n)
			}
		}
	}
	h.mu.Unlock()
	if h.onViews != nil {
		h.onViews(names)
	}
}
