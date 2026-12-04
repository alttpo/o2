package spectate

import (
	"encoding/binary"
	"log"
	"o2/games/alttp/underworldmap"
	"time"
)

// The item menu and text boxes: BG3 as the player's screen has it while they're in one, drawn with the game's own
// routines in the hub's menus emulator (underworldmap.Menus) from the player's menu state (MenuSnapshot), which
// watched players send while they're in a menu:
//
//   - the item menu ($0E $01): BG3's second screen, the menu, scrolled down over the screen by the player's BG3 scroll;
//     its flashing circle counts frames from the timer the player sent, as their game does;
//   - text boxes ($0E $02 and $0B, $1B, and $12 from $08 on): the box over BG3's first screen, and the characters'
//     tiles, followed through the message by a text session of the view's, which draws it on a frame at a time
//     between the player's states as their game does.

// menus returns the hub's menus emulator, or nil while it's being made (the first time a view needs it) or if the
// ROM has none.
func (h *Hub) menus() *underworldmap.Menus {
	h.menusOnce.Do(func() {
		go func() {
			m, err := underworldmap.NewMenus(h.rom)
			if err != nil {
				log.Printf("spectate: menus: %v\n", err)
				return
			}
			h.menusReady.Store(m)
			h.wakeAll()
		}()
	})
	return h.menusReady.Load()
}

// wakeAll wakes every view.
func (h *Hub) wakeAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, v := range h.views {
		if v != nil {
			v.wake()
		}
	}
}

// inItemMenu reports whether the player is in the item menu; inText whether in a module that shows text boxes.
func inItemMenu(p *PlayerSnapshot) bool { return p.Module == 0x0E && p.SubModule == 0x01 }

func inText(p *PlayerSnapshot) bool {
	switch p.Module {
	case 0x0E:
		return p.SubModule == 0x02 || p.SubModule == 0x0B
	case 0x1B:
		return true
	case 0x12:
		return p.SubModule >= 0x08
	}
	return false
}

// framesSince is the game frames from t to now.
func framesSince(t, now time.Time) int {
	if now.Before(t) {
		return 0
	}
	return int(now.Sub(t).Seconds() * 60.0988)
}

// itemMenu returns the item menu's tilemap while p is in it, with BG3's scroll, or nil.
func (r *renderer) itemMenu(p *PlayerSnapshot, now time.Time) (t *[underworldmap.BG3ScreenSize]uint16, hofs, vofs int) {
	m := p.Menu
	if !inItemMenu(p) || m == nil || m.ItemAt.IsZero() {
		return nil, 0, 0
	}
	menus := r.h.menus()
	if menus == nil {
		return nil, 0, 0
	}
	st := underworldmap.ItemMenuState{SRAM: p.SRAM, State: m.Item[0], Item: m.Item[2], BottleRow: m.Item[5],
		Timer: m.Item[7], Dungeon: m.Dungeon}
	if st.State == 4 || st.State == 10 {
		// the circle flashes by the timer, which counts frames from what the player sent:
		st.Timer += uint8(framesSince(m.ItemAt, now))
		r.animated = true
	}
	t, err := menus.ItemMenu(st)
	if err != nil {
		if e := err.Error(); e != r.lastErr {
			r.lastErr = e
			log.Printf("spectate: item menu: %v\n", err)
		}
		return nil, 0, 0
	}
	if p.BGOffsValid {
		return t, int(p.BG3XOffs), int(p.BG3YOffs)
	}
	// without the player's BG3 scroll: down while it's open (ItemMenu_Open takes it to -232):
	switch st.State {
	case 0, 1, 2, 5, 6:
		return t, 0, 0
	}
	return t, 0, -232
}

// textState is the player's text state as the menus emulator takes it.
func textState(p *PlayerSnapshot) underworldmap.TextState {
	b := p.Menu.Text[:]
	return underworldmap.TextState{
		SRAM:            p.SRAM,
		Module:          p.Module,
		TopLeft:         binary.LittleEndian.Uint16(b[0x02:]),
		Render:          b[0x04],
		MessagingModule: b[0x08],
		ReadPos:         binary.LittleEndian.Uint16(b[0x09:]),
		Scroll:          b[0x0F],
		Choice:          b[0x18],
		Wait2:           b[0x19],
		Message:         binary.LittleEndian.Uint16(b[0x20:]),
		Number:          binary.LittleEndian.Uint16(b[0x22:]),
		Parent:          p.Menu.TextParent,
		Alt:             p.Menu.TextAlt,
	}
}

// maxTextFrames is the most frames a view's text session draws on by itself at once:
const maxTextFrames = 120

// textBox returns the text box on p's screen, or nil, stepping the view's text session through the message.
func (r *renderer) textBox(p *PlayerSnapshot, now time.Time) *underworldmap.TextScreen {
	m := p.Menu
	if !inText(p) || m == nil || m.TextAt.IsZero() {
		r.closeText()
		return nil
	}
	menus := r.h.menus()
	if menus == nil {
		return nil
	}
	frame := gameFrame(now)
	frames := 0
	if r.text == nil {
		r.text = menus.NewTextSession()
	} else {
		frames = min(max(frame-r.textFrame, 0), maxTextFrames)
	}
	r.textFrame = frame
	ts, err := r.text.Step(textState(p), frames)
	if err != nil {
		if e := err.Error(); e != r.lastErr {
			r.lastErr = e
			log.Printf("spectate: text: %v\n", err)
		}
		r.closeText()
		return nil
	}
	if ts != nil {
		// the text draws on by itself:
		r.animated = true
	}
	return ts
}

// closeText lets the view's text session go.
func (r *renderer) closeText() {
	if r.text != nil {
		r.text.Close()
		r.text = nil
	}
}

// drawFileSelect draws the file select's modules ($01-$04) with the game's own (underworldmap.Menus.FileSelect), from
// the player's cursors and save files, or shows the module's title card until they came.
func (r *renderer) drawFileSelect(pix []byte, p *PlayerSnapshot, now time.Time) uint8 {
	r.animated, r.fading = false, false
	r.closeText()
	m := p.Menu
	menus := r.h.menus()
	if m == nil || m.FileSelectAt.IsZero() || m.SaveFilesAt.IsZero() || menus == nil {
		fillBlack(pix)
		return StatusTitleCard
	}
	st := underworldmap.FileSelectState{Module: p.Module, SubModule: p.SubModule, SubSubModule: p.SubSubModule,
		Cursors: m.Cursors, NameEntry: m.NameEntry, NameScroll: m.NameScroll, NameSlot: m.NameSlot,
		SaveFiles: m.SaveFiles, Frame: uint8(r.frameAt(now))}
	s, err := menus.FileSelect(st)
	if err != nil {
		if e := err.Error(); e != r.lastErr {
			r.lastErr = e
			log.Printf("spectate: file select: %v\n", err)
		}
		fillBlack(pix)
		return StatusTitleCard
	}
	// the fairy's wings flap and the copy's header blinks by the frame counter:
	r.animated = true
	renderPPU(pix, s, r.ramp)
	return StatusOK
}
