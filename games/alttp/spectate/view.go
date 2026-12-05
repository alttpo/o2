package spectate

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"log"
	"o2/games/alttp/underworldmap"
	"sync"
	"time"
)

// A frame is a FrameHeaderSize header, `u32 seq, u8 status, u16 room or area, u8 module`, then the 256x224 screen as
// RGBA.
const (
	FrameHeaderSize = 8
	FramePixels     = underworldmap.ViewWidth * underworldmap.ViewHeight * 4
	FrameSize       = FrameHeaderSize + FramePixels
)

// Frame statuses. Anything but StatusOK keeps the last picture.
const (
	StatusOK = iota
	// StatusLoading: the room or area is loading:
	StatusLoading
	// StatusNotInGame: the player hasn't loaded a game:
	StatusNotInGame
	// StatusNoPlayer: no player of that name is in the group (none picked, or they left):
	StatusNoPlayer
	// StatusNeedsMultiSector: the server can't put the spectator in more than one sector, and another view has it:
	StatusNeedsMultiSector
	// StatusError: the room or area didn't load:
	StatusError
	// StatusTooManyPlaces: the other views' players are in as many rooms and areas as the server takes:
	StatusTooManyPlaces
	// StatusTitleCard: the player is in a module views don't draw (the intro, the attract mode, the credits; see
	// titleCardModule), which the page names over a black picture by the frame's module:
	StatusTitleCard
)

// titleCardModule reports whether views show module m as a title card rather than drawing it: the title screen and
// intro ($00), loading the game ($05), the attract mode ($14), the Triforce room ($19) and the credits ($1A).
func titleCardModule(m uint8) bool {
	switch m {
	case 0x00, 0x05, 0x14, 0x19, 0x1A:
		return true
	}
	return false
}

// fillBlack fills pix (RGBA) with opaque black.
func fillBlack(pix []byte) {
	for i := 0; i < len(pix); i += 4 {
		pix[i], pix[i+1], pix[i+2], pix[i+3] = 0, 0, 0, 0xFF
	}
}

// StatusStale is or'ed into a status when the player's state hasn't changed for staleAfter.
const StatusStale = 0x80

// Players send their location only when it changes, and in full every 60 frames (o2's locationKeyRefresh, alttpo's
// location_key_refresh), so a player standing still (as through the iris opening on a room) is heard from once a
// second; stale is having missed about two of those. A stale view still shows the player's screen as last heard of.
const staleAfter = 2 * time.Second

// View is one view of the spectator's: the player it shows, always under the player's own camera (their BG2 scroll),
// as their screen shows it.
type View struct {
	h  *Hub
	id int

	mu   sync.Mutex
	name string

	wakeCh chan struct{}
}

func newView(h *Hub, id int) *View {
	return &View{h: h, id: id, wakeCh: make(chan struct{}, 1)}
}

func (v *View) ID() int { return v.id }

func (v *View) wake() {
	select {
	case v.wakeCh <- struct{}{}:
	default:
	}
}

func (v *View) player() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.name
}

// SetPlayer points the view at the player named name.
func (v *View) SetPlayer(name string) {
	v.mu.Lock()
	changed := v.name != name
	v.name = name
	v.mu.Unlock()
	if changed {
		v.h.viewsChanged()
	}
	v.wake()
}

// Control applies a control message from the browser: `{"player": name}`. Other fields (an older page's "camera")
// are ignored.
func (v *View) Control(msg []byte) error {
	var c struct {
		Player *string `json:"player"`
	}
	if err := json.Unmarshal(msg, &c); err != nil {
		return err
	}
	if c.Player != nil {
		v.SetPlayer(*c.Player)
	}
	return nil
}

// Close closes the view; its player's sector is left if no other view needs it.
func (v *View) Close() { v.h.close(v) }

// frameInterval is how often a view renders when anything changed: the players' own frame rate.
const frameInterval = time.Second / 60

// Run renders the view's frames until ctx is done or send fails, and sends each with send, which writes it to the
// view's socket. Rendering and sending run on goroutines of their own: a frame that is ready while the last is
// still being sent replaces any frame waiting, so a slow socket drops frames rather than falling behind. Frames
// identical to the last sent aren't sent.
func (v *View) Run(ctx context.Context, send func(frame []byte) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// three buffers: one being sent, one waiting, one being rendered:
	free := make(chan []byte, 3)
	for i := 0; i < cap(free); i++ {
		free <- make([]byte, FrameSize)
	}
	mailbox := make(chan []byte, 1)
	errc := make(chan error, 1)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case b := <-mailbox:
				err := send(b)
				free <- b
				if err != nil {
					errc <- err
					cancel()
					return
				}
			}
		}
	}()

	r := newRenderer(v.h)
	defer r.closeText()
	ticker := time.NewTicker(frameInterval)
	defer ticker.Stop()
	// a player whose state stops changing turns stale without anything waking the view:
	staleTicker := time.NewTicker(staleAfter / 4)
	defer staleTicker.Stop()
	dirty := true
	for {
		select {
		case <-ctx.Done():
			select {
			case err := <-errc:
				return err
			default:
				return ctx.Err()
			}
		case <-v.wakeCh:
			dirty = true
			continue
		case <-staleTicker.C:
			dirty = true
			continue
		case <-ticker.C:
		}
		if !dirty {
			continue
		}
		var buf []byte
		select {
		case buf = <-free:
		default:
			// all three buffers are in flight; try again next tick:
			continue
		}
		status := r.render(buf, v.h.roster.Load(), v.player(), time.Now())
		// waiting for something that changes by itself (a load, staleness, the animated tiles), so keep rendering:
		dirty = status != StatusOK && status != StatusTitleCard || r.animated || r.fading
		if !r.changed(buf) {
			free <- buf
			continue
		}
		for {
			select {
			case mailbox <- buf:
			default:
				select {
				case old := <-mailbox:
					free <- old
				default:
				}
				continue
			}
			break
		}
	}
}

// renderer draws a view's frames. It belongs to one view's render goroutine.
type renderer struct {
	h       *Hub
	loader  *underworldmap.Loader
	layers  *underworldmap.Layers
	sprites spritePlane
	overlay underworldmap.Overlay
	seq     uint32
	// the last frame sent (its header without seq, and its picture), which frames that show nothing new keep:
	last    []byte
	lastErr string
	// noSub leaves the subscreen out (an area's overlay), noObjects a room's objects, and noHUD the HUD, for tests
	// comparing with an emulator:
	noSub, noObjects, noHUD bool
	// BG3 last drawn (the HUD, the item menu and the text box), what it was drawn from, and its tilemap and chrs:
	hudPlane *hudPlane
	bg3Key   bg3Key
	bg3Map   [2 * underworldmap.BG3ScreenSize]uint16
	bg3Chr   []byte
	// menusOnly draws the item menu and text box though noHUD is set, for tests comparing them with an emulator:
	menusOnly bool
	// text follows the player's messages, and textFrame is the game frame it was last stepped at (see menus.go):
	text      *underworldmap.TextSession
	textFrame int
	// ramp turns the PPU's 5-bit colours into the frame's (BsnesRamp; LinearRamp for tests comparing with an
	// emulator's linear screenshots):
	ramp *Ramp
	// animated is whether the last frame drawn has animated BG tiles or rupees, which change without the player
	// changing:
	animated bool
	// frameAt is the game frame shown at a time, which picks the animated tiles' frame (gameFrame; tests comparing
	// with an emulator use its own):
	frameAt func(now time.Time) int
	// fade follows the player through the game's fades, and fading is whether the last frame was fading in or out,
	// which changes without the player changing:
	fade   fadeState
	fading bool
	// cgram is the palette the last frame was drawn with; carry is the last area's, for carryName, which the next
	// area keeps the groups it doesn't load of (Scene.PalKept):
	cgram     [0x100]uint16
	carry     [0x100]uint16
	carryName string
}

func newRenderer(h *Hub) *renderer {
	return &renderer{h: h, loader: h.loader, layers: underworldmap.NewViewLayers(), last: make([]byte, FrameSize),
		ramp: &BsnesRamp, frameAt: gameFrame}
}

// render renders the view of the player named name into buf, and returns the frame's status.
func (r *renderer) render(buf []byte, roster *Roster, name string, now time.Time) (status uint8) {
	var n uint16
	var module uint8
	pix := buf[FrameHeaderSize:]
	status = r.draw(pix, roster, name, now, &n, &module)
	if st := status &^ StatusStale; st != StatusOK && st != StatusTitleCard {
		// keep the last picture:
		copy(pix, r.last[FrameHeaderSize:])
	}
	binary.LittleEndian.PutUint32(buf, r.seq)
	buf[4] = status
	binary.LittleEndian.PutUint16(buf[5:], n)
	buf[7] = module
	return status &^ StatusStale
}

// changed reports whether buf differs from the last frame sent, and if so makes it the last and numbers it.
func (r *renderer) changed(buf []byte) bool {
	if bytes.Equal(buf[4:], r.last[4:]) {
		return false
	}
	r.seq++
	binary.LittleEndian.PutUint32(buf, r.seq)
	copy(r.last, buf)
	return true
}

func (r *renderer) draw(pix []byte, roster *Roster, name string, now time.Time, n *uint16, module *uint8) uint8 {
	p := roster.Player(name)
	if p == nil {
		return StatusNoPlayer
	}
	*module = p.Module
	if p.InUnderworld() {
		*n = p.Room()
	} else {
		*n = uint16(p.Area())
	}
	if titleCardModule(p.Module) {
		fillBlack(pix)
		r.animated, r.fading = false, false
		return StatusTitleCard
	}
	if p.Module >= 0x01 && p.Module <= 0x04 {
		// the file select, copying, erasing and naming a file:
		return r.drawFileSelect(pix, p, now)
	}
	if !p.InGame {
		return StatusNotInGame
	}
	if p.Module == 0x1B {
		// choosing where to start: a text box on a black screen:
		r.drawTextOnly(pix, p, now)
		return StatusOK
	}
	if !roster.inSector(p.Sector()) {
		switch {
		case !roster.MultiSector && len(roster.Sectors) > 0:
			return StatusNeedsMultiSector
		case roster.MultiSector && len(roster.Sectors) >= MaxViews:
			return StatusTooManyPlaces
		}
	}
	// the game's fades and blanks, during which the view keeps showing the player where they were:
	p, fk, brightness, wash := r.fade.update(p, now)
	r.fading = fk == fadeOut || fk == fadeIn || fk == fadeWarp
	if fk == fadeWarp && wash.down == 0 && p.Location&0x010000 == 0 {
		// load the other world's area while the screen washes out, to show it as the screen comes back:
		r.scene(p, p.Location^0x40)
	}
	if fk == fadeBlack {
		fillBlack(pix)
		r.animated = false
		return StatusOK
	}
	scene, ready, err := r.scene(p, p.Location)
	if !ready {
		return StatusLoading
	}
	if err != nil {
		if e := err.Error(); e != r.lastErr {
			r.lastErr = e
			log.Printf("spectate: %v\n", err)
		}
		return StatusError
	}
	// the player's own camera:
	x, y := int(p.XOffs), int(p.YOffs)
	r.drawOverlay(scene, roster, p)
	r.layers.Frame = r.frameAt(now)
	r.layers.Crystal = 0
	if p.CrystalValid && p.InUnderworld() {
		r.layers.Crystal = p.Crystal
	}
	r.layers.Star = p.StarValid && p.StarSwapped && p.StarRoom == p.Room() && p.InUnderworld()
	r.animated = scene.AnimChr[0] != nil
	// the first line the SNES shows is scanline 1, so screen row n shows BG line VOFS + n + 1 (sprites' Y already
	// counts from there):
	bx, by := scene.OverlayScroll(x, y)
	dark := darknessOf(scene, roster, p, r.h.menus())
	if p.BGOffsValid {
		// BG1's own scroll, as far from BG2's as the player's (moving water and floors, layers offset from each other,
		// overlays drifting, the lamp's cone in a dark room):
		bx, by = x+int(int16(p.BG1XOffs-p.XOffs)), y+int(int16(p.BG1YOffs-p.YOffs))
	} else if dark.cone() {
		// the cone in front of Link, as if he faced down:
		bx, by = lampConeScroll(x, y, p.X, p.Y, 1)
	}
	// the screen's palette, color math and screens are those of the room or area being entered while the screen
	// scrolls to it, which the game loads before it scrolls:
	screen := scene
	if next := r.nextScene(p, scene, x, y+1); next != nil {
		// each drawn within its own bounds, so that the room or area being entered shows beside the one left:
		r.layers.Clear()
		scene.DrawViewClipped(r.layers, x, y+1, &r.overlay)
		next.DrawViewClipped(r.layers, x, y+1, nil)
		scene.DrawOverlay(r.layers, bx, by+1)
		r.animated = r.animated || next.AnimChr[0] != nil
		screen = next
	} else {
		scene.DrawViewBG1(r.layers, x, y+1, bx, by+1, &r.overlay)
	}
	r.cgram = screen.CGRAM
	if !screen.Wrap {
		// an area keeps the last area's colours where it doesn't load its own:
		if r.carryName == name {
			screen.CarryPalette(&r.cgram, &r.carry)
		}
		r.carry, r.carryName = r.cgram, name
	}
	// a warp to the other world washes the palette out to white and back:
	wash.apply(&r.cgram)
	// the room's objects behind the players, unless the player's whole OAM table has them as they are:
	clear(r.sprites[:])
	if !r.noObjects && !(p.InGame && p.OAMFresh(now)) {
		r.sprites.drawObjects(scene, x, y, &r.cgram, r.layers.Crystal)
	}
	// the player's name table 1 for their whole OAM table: the sheets they have, else the room's or area's:
	objChr := screen.ObjChr
	if p.OAMFresh(now) {
		if b := r.h.objChr(p.OAMSheets); b != nil {
			objChr = b
		}
	}
	// rupees spin by themselves, as the animated BG tiles change:
	if r.sprites.drawPlayersOver(roster, p, x, y, &r.cgram, r.h.commonChrs(p), objChr, r.h.rupeeTiles(r.layers.Frame), r.h.dropGfx(), now) {
		r.animated = true
	}
	sc := screensOf(screen)
	if screen == scene {
		sc = dark.apply(sc, screen.Effect)
	} else {
		sc = darknessOf(screen, roster, p, r.h.menus()).apply(sc, screen.Effect)
	}
	if r.noSub {
		sc.sub = 0
	}
	sc.hud, sc.hudPal = r.hud(p, now, false)
	compose(pix, r.layers, &r.sprites, &r.cgram, sc, dim(r.ramp, brightness))
	status := uint8(StatusOK)
	if now.Sub(p.Updated) >= staleAfter {
		status |= StatusStale
	}
	return status
}

// drawTextOnly draws BG3's text box alone on a black screen, as the game shows choosing where to start.
func (r *renderer) drawTextOnly(pix []byte, p *PlayerSnapshot, now time.Time) {
	r.animated, r.fading = false, false
	r.layers.Clear()
	clear(r.sprites[:])
	var cgram [0x100]uint16
	sc := screens{}
	sc.hud, sc.hudPal = r.hud(p, now, true)
	compose(pix, r.layers, &r.sprites, &cgram, sc, r.ramp)
}

// scene returns the scene of location loc as player p has it (their save data; in the underworld, the room loaded
// through the entrance the map drew it with, else p's), loading it if it isn't yet (ready false).
func (r *renderer) scene(p *PlayerSnapshot, loc uint32) (s *underworldmap.Scene, ready bool, err error) {
	var key underworldmap.SceneKey
	if loc&0x010000 != 0 {
		room := uint16(loc & 0xFFFF)
		entrance, ok := r.h.roomEntrance(room)
		if !ok {
			entrance = uint8(p.DungeonEntrance)
		}
		key = underworldmap.RoomKey(room, entrance, p.SRAM)
	} else {
		key = r.loader.Layout().Key(uint8(loc), p.X, p.SRAM)
	}
	return r.loader.Scene(key, p.SRAM)
}

// nextScene returns, while p's screen scrolls from their room or area (s) to another, the scene of the other one
// that the screen scrolled to (x, y) shows, if it's loaded. Players report the place they leave until the screen
// has scrolled (see isInScreenTransition), and the screen is in the underworld's or overworld's coordinates
// throughout, so the other place is the one under the part of the screen outside s.
func (r *renderer) nextScene(p *PlayerSnapshot, s *underworldmap.Scene, x, y int) *underworldmap.Scene {
	if !isInScreenTransition(p.Module, p.SubModule) {
		return nil
	}
	b := s.Bounds()
	for _, c := range [...]image.Point{
		{x, y}, {x + underworldmap.ViewWidth - 1, y},
		{x, y + underworldmap.ViewHeight - 1}, {x + underworldmap.ViewWidth - 1, y + underworldmap.ViewHeight - 1},
	} {
		if c.In(b) {
			continue
		}
		loc, ok := locationAt(r.loader.Layout(), p.Location, c)
		if !ok {
			continue
		}
		next, ready, err := r.scene(p, loc)
		if !ready || err != nil {
			// loading; the screen shows only s meanwhile:
			return nil
		}
		return next
	}
	return nil
}

// locationAt returns the location of the room or area at point c in the coordinates of location loc's world (the
// underworld, or loc's overworld, laid out as layout says).
func locationAt(layout *underworldmap.AreaLayout, loc uint32, c image.Point) (uint32, bool) {
	if c.X < 0 || c.Y < 0 {
		return 0, false
	}
	col, row := c.X/underworldmap.RoomPixels, c.Y/underworldmap.RoomPixels
	if loc&0x010000 != 0 {
		room := row*0x10 + col
		if col >= 0x10 || room >= underworldmap.RoomCount {
			return 0, false
		}
		return loc&^0xFFFF | uint32(room), true
	}
	area := uint8(loc)
	if area >= 0x80 || col >= 8 || row >= 8 {
		return 0, false
	}
	return loc&^0xFF | uint32(layout.Parent(area&0x40|uint8(row*8+col))), true
}

// gameFrame is the frame of a game running since the epoch at the SNES's 60.0988 frames a second, which the animated
// BG tiles follow.
func gameFrame(now time.Time) int {
	return int(float64(now.UnixNano()) * 60.0988e-9)
}

// drawOverlay makes the overlay of what the players changed in p's room or area since it loaded. In an area, the
// map16 change logs: the other players' first, in index order, as p's game applied them, then p's own, which wins.
// In a room, its shutters as p's game has them, and p's manipulable objects.
func (r *renderer) drawOverlay(s *underworldmap.Scene, roster *Roster, p *PlayerSnapshot) {
	for bg := range r.overlay {
		if r.overlay[bg] != nil {
			clear(r.overlay[bg])
		}
	}
	if p.InUnderworld() {
		if p.StarValid && p.StarRoom == p.Room() {
			s.SetHoles(&r.overlay, p.StarOverlay)
		}
		if p.ShuttersValid && p.ShuttersRoom == p.Room() {
			s.SetShutters(&r.overlay, p.ShuttersOpen)
		}
		if p.ManipRoom == p.Room() {
			s.SetManip(&r.overlay, p.Manip)
		}
		// the torches the players in the room lit, which every one of them sees lit (see darknessOf):
		var lit uint16
		for _, o := range roster.Players {
			if o.TorchesValid && locationsEqual(o.Location, p.Location) {
				lit |= o.TorchesLit
			}
		}
		s.SetTorches(&r.overlay, lit)
		return
	}
	defer func() {
		// the wooden door Link walks into, which the game opens without logging it, open as the iris closes:
		if p.Module != 0x0F {
			return
		}
		if pos, ok := doorUnderLink(s, p.X, p.Y); ok {
			s.SetMap16(&r.overlay, uint16(pos), r.h.doorLeft)
			s.SetMap16(&r.overlay, uint16(pos+2), r.h.doorRight)
		}
	}()
	apply := func(o *PlayerSnapshot) {
		if o.Map16Loc != p.Location {
			return
		}
		for _, e := range o.Map16 {
			s.SetMap16(&r.overlay, e.Pos, e.Tile)
		}
	}
	for _, o := range roster.Players {
		if o != p {
			apply(o)
		}
	}
	apply(p)
}
