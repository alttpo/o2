package underworldmap

import (
	"container/list"
	"fmt"
	"hash/fnv"
	"sync"
)

// Loader loads one room or area on demand, as a player's game has it: with their save data, so that the doors they
// opened and the walls they bombed load opened. It has its own emulator, so it never waits for the map's generation
// and the map never waits for it. Scenes are memoized (sceneMemoSize of them), keyed by what they were loaded from, and
// loaded on a goroutine of their own: Room and Area return at once.
type Loader struct {
	rom []byte
	// layout is the ROM's overworld layout:
	layout *AreaLayout

	// emuLock guards e, which is made on the first load:
	emuLock sync.Mutex
	e       *emu
	defs    []uint16
	// emptySet is a sprite set that names no sheets, found by ObjChrOf the first time, if emptySetOK:
	emptySet   uint8
	emptySetOK bool

	memoLock sync.Mutex
	memo     map[SceneKey]*list.Element
	lru      *list.List
	// the keys to load, newest first, and whether the worker runs:
	queue   []SceneKey
	working bool
	// what each queued key loads from:
	pending map[SceneKey]sceneRequest
}

// sceneMemoSize is how many scenes a Loader keeps: enough for 8 views moving between rooms and back.
const sceneMemoSize = 64

// SceneKey identifies a scene by what it's loaded from.
type SceneKey struct {
	Area bool
	// N is the room, or the area, or for a special area its room ($0180..; see SpecialArea):
	N uint16
	// Entrance is the entrance a room is loaded through:
	Entrance uint8
	// Flags is a hash of the save data the scene depends on:
	Flags uint64
}

type sceneRequest struct {
	sram []byte
}

type memoEntry struct {
	key   SceneKey
	scene *Scene
	err   error
}

// SRAM offsets ($7EF000 + offset) of the save data scenes depend on:
const (
	// RoomFlagsOffs is the rooms' save data, 2 bytes per room:
	RoomFlagsOffs = 0x000
	RoomFlagsSize = 0x250
	// AreaFlagsOffs is the overworld's, a byte per area, then more events:
	AreaFlagsOffs = 0x280
	AreaFlagsSize = 0xC0
	// ProgressOffs is the game's progress ($7EF3C5 on), which changes the areas' graphics (the rain) and overlays:
	ProgressOffs = 0x3C5
	ProgressSize = 5
)

// NewLoader makes a loader of rom's rooms and areas. Its emulator starts on the first load.
func NewLoader(rom []byte) *Loader {
	if len(rom)&0x7FFF == 0x200 {
		rom = rom[0x200:]
	}
	return &Loader{
		rom:     rom,
		layout:  AreaLayoutFor(rom),
		memo:    make(map[SceneKey]*list.Element),
		lru:     list.New(),
		pending: make(map[SceneKey]sceneRequest),
	}
}

// RoomKey is the key of a room loaded through entrance with the save data sram (from $7EF000, at least up to the
// end of the room flags; shorter is taken as zeros).
func RoomKey(room uint16, entrance uint8, sram []byte) SceneKey {
	o := RoomFlagsOffs + int(room)*2
	// the progress too, which the room's objects (NPCs) check as they load:
	return SceneKey{N: room, Entrance: entrance, Flags: hashBytes(slice(sram, o, 2), slice(sram, ProgressOffs, ProgressSize))}
}

// Layout is the ROM's overworld layout.
func (l *Loader) Layout() *AreaLayout { return l.layout }

// AreaKey is VanillaAreaLayout's Key.
func AreaKey(area uint8, x uint16, sram []byte) SceneKey { return VanillaAreaLayout.Key(area, x, sram) }

// Key is the key of the area $8A says Link is in, at x in the overworld's coordinates (which of a special area's
// parts he is in), with the save data sram.
func (l *AreaLayout) Key(area uint8, x uint16, sram []byte) SceneKey {
	n := uint16(l.Parent(area))
	if area >= 0x80 {
		n = uint16(area)
		if sa, ok := SpecialAreaAt(area, x); ok {
			n = sa.Room
		}
	}
	return SceneKey{Area: true, N: n, Flags: hashBytes(slice(sram, AreaFlagsOffs+int(area), 1), slice(sram, ProgressOffs, ProgressSize))}
}

func slice(b []byte, o, n int) []byte {
	out := make([]byte, n)
	if o < len(b) {
		copy(out, b[o:])
	}
	return out
}

func hashBytes(bs ...[]byte) uint64 {
	h := fnv.New64a()
	for _, b := range bs {
		_, _ = h.Write(b)
	}
	return h.Sum64()
}

// Scene returns the scene of key if it's loaded (or failed to load). Otherwise it queues the load, with the save data
// sram, and returns ready false; the load runs on the loader's own goroutine.
func (l *Loader) Scene(key SceneKey, sram []byte) (s *Scene, ready bool, err error) {
	l.memoLock.Lock()
	defer l.memoLock.Unlock()
	if el, ok := l.memo[key]; ok {
		l.lru.MoveToFront(el)
		m := el.Value.(*memoEntry)
		return m.scene, true, m.err
	}
	if _, queued := l.pending[key]; !queued {
		l.pending[key] = sceneRequest{sram: append([]byte(nil), sram...)}
		l.queue = append(l.queue, key)
	}
	if !l.working {
		l.working = true
		go l.work()
	}
	return nil, false, nil
}

// Idle reports whether no load is queued or running.
func (l *Loader) Idle() bool {
	l.memoLock.Lock()
	defer l.memoLock.Unlock()
	return !l.working && len(l.queue) == 0
}

// work loads the queued scenes, the newest asked for first, since a view that moved on wants the room it's in now.
func (l *Loader) work() {
	for {
		l.memoLock.Lock()
		if len(l.queue) == 0 {
			l.working = false
			l.memoLock.Unlock()
			return
		}
		key := l.queue[len(l.queue)-1]
		l.queue = l.queue[:len(l.queue)-1]
		req := l.pending[key]
		l.memoLock.Unlock()

		s, err := l.load(key, req.sram)

		l.memoLock.Lock()
		delete(l.pending, key)
		l.memo[key] = l.lru.PushFront(&memoEntry{key: key, scene: s, err: err})
		for l.lru.Len() > sceneMemoSize {
			old := l.lru.Back()
			l.lru.Remove(old)
			delete(l.memo, old.Value.(*memoEntry).key)
		}
		l.memoLock.Unlock()
	}
}

// LoadRoom loads a room through entrance with the save data sram, now, without the memo.
func (l *Loader) LoadRoom(room uint16, entrance uint8, sram []byte) (*Scene, error) {
	return l.load(SceneKey{N: room, Entrance: entrance}, sram)
}

// LoadArea loads an area with the save data sram, now, without the memo.
func (l *Loader) LoadArea(area uint8, sram []byte) (*Scene, error) {
	return l.load(SceneKey{Area: true, N: uint16(l.layout.Parent(area))}, sram)
}

// LoadSpecialArea loads the special area of room ($0180..) with the save data sram, now, without the memo.
func (l *Loader) LoadSpecialArea(room uint16, sram []byte) (*Scene, error) {
	return l.load(SceneKey{Area: true, N: room}, sram)
}

func (l *Loader) load(key SceneKey, sram []byte) (s *Scene, err error) {
	l.emuLock.Lock()
	defer l.emuLock.Unlock()
	if l.e == nil {
		if err = l.start(); err != nil {
			return nil, err
		}
	}
	e := l.e
	// the player's save data goes in after every restore of the emulator's snapshot, so the loads see it:
	e.onRestore = func(w []byte) {
		writeSave(w, sram, RoomFlagsOffs, RoomFlagsSize)
		writeSave(w, sram, AreaFlagsOffs, AreaFlagsSize)
		writeSave(w, sram, ProgressOffs, ProgressSize)
	}
	defer func() { e.onRestore = nil }()

	if key.Area && key.N >= 0x80 {
		sa, ok := specialAreaOfRoom(key.N)
		if !ok {
			return nil, fmt.Errorf("underworldmap: no special area $%03x", key.N)
		}
		if err = e.loadSpecialArea(sa); err != nil {
			return nil, fmt.Errorf("underworldmap: special area $%03x: %w", key.N, err)
		}
		s = e.readAreaScene(sa.Area, sa.Size, l.defs)
		e.readObjChr(s)
		return s, nil
	}
	if key.Area {
		area := uint8(key.N)
		size := e.layout.Size(area)
		if err = e.loadArea(e.layout.Place(area, uint16(size/2), uint16(size/2))); err != nil {
			return nil, fmt.Errorf("underworldmap: area $%02x: %w", area, err)
		}
		s = e.readAreaScene(area, size, l.defs)
		e.readObjChr(s)
		return s, nil
	}

	start, err := e.loadEntrance(key.Entrance)
	if err != nil {
		return nil, fmt.Errorf("underworldmap: entrance $%02x: %w", key.Entrance, err)
	}
	if start != key.N {
		if err = e.loadRoom(key.N); err != nil {
			return nil, fmt.Errorf("underworldmap: room $%03x: %w", key.N, err)
		}
	}
	s = e.readRoomScene()
	e.readRoomObjects(s)
	if err = e.readHoles(s); err != nil {
		return nil, fmt.Errorf("underworldmap: room $%03x: holes: %w", key.N, err)
	}
	if err = e.readShutters(s); err != nil {
		return nil, fmt.Errorf("underworldmap: room $%03x: shutters: %w", key.N, err)
	}
	if err = e.readTorches(s); err != nil {
		return nil, fmt.Errorf("underworldmap: room $%03x: torches: %w", key.N, err)
	}
	e.readObjChr(s)
	return s, nil
}

// spriteSheetsWRAM is sprite_gfx_subset_0..3 ($7EC2FC), the sprite sheets InitializeTilesets loads into OBJ name
// table 1; a sprite set ($0AA3) keeps the sheets of those it names none for:
const spriteSheetsWRAM = 0xC2FC

// ObjChrOf returns the OBJ chrs $000-$1FF with sprite sheets sheets in name table 1, as the game's
// InitializeTilesets loads them (name table 0 as it loads it for the snapshot's place), with a sprite set that names
// no sheets.
func (l *Loader) ObjChrOf(sheets [4]uint8) ([]byte, error) {
	l.emuLock.Lock()
	defer l.emuLock.Unlock()
	if l.e == nil {
		if err := l.start(); err != nil {
			return nil, err
		}
	}
	e := l.e
	if e.pcLoadSpriteSheets == 0 {
		return nil, fmt.Errorf("underworldmap: no sprite sheet loader")
	}
	if !l.emptySetOK {
		// the first set that keeps all 4 sheets:
		found := false
		for set := 0; set < 0x100 && !found; set++ {
			sentinel := [4]uint8{0x5A, 0x5B, 0x5C, 0x5D}
			if err := l.loadSpriteSheets(uint8(set), sentinel); err != nil {
				return nil, err
			}
			if [4]uint8(e.sys.WRAM[spriteSheetsWRAM:spriteSheetsWRAM+4]) == sentinel {
				l.emptySet, found = uint8(set), true
			}
		}
		if !found {
			return nil, fmt.Errorf("underworldmap: no sprite set without sheets")
		}
		l.emptySetOK = true
	}
	if err := l.loadSpriteSheets(l.emptySet, sheets); err != nil {
		return nil, err
	}
	return append([]byte(nil), e.ppu.VRAM[objectChrVRAM:objectChrVRAM+objectChrSize]...), nil
}

// loadSpriteSheets runs InitializeTilesets' sprite sheets with sprite set set and sheets as the last ones loaded.
func (l *Loader) loadSpriteSheets(set uint8, sheets [4]uint8) error {
	e := l.e
	e.restore()
	w := e.sys.WRAM[:]
	w[0x0AA3] = set
	copy(w[spriteSheetsWRAM:], sheets[:])
	return e.call(e.pcLoadSpriteSheets)
}

// writeSave copies n bytes of the save data from offset o into WRAM's copy of it ($7EF000).
func writeSave(w []byte, sram []byte, o, n int) {
	copy(w[0xF000+o:0xF000+o+n], slice(sram, o, n))
}

func (l *Loader) start() error {
	a, err := addressesFor(l.rom)
	if err != nil {
		return err
	}
	tables, ok := findOverworldTables(l.rom)
	if !ok {
		return fmt.Errorf("underworldmap: no overworld tile tables in the ROM")
	}
	e, err := newEmu(l.rom, a)
	if err != nil {
		return err
	}
	// the views draw dark rooms with the lamp's cones (see Scene.LightsOut), which the map leaves out:
	o := romOffset(a.roomDrawLampCones)
	e.sys.ROM[o] = l.rom[o]
	defs := make([]uint16, 0x4000)
	for i := range defs {
		defs[i] = e.rom16(tables.map16 + uint32(i)*2)
	}
	l.e, l.defs = e, defs
	return nil
}
