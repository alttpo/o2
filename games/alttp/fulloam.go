package alttp

import (
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"io"
	"o2/client/protocol05"
	"o2/games/alttp/spectate"
	"o2/games/alttp/underworldmap"
	"o2/snes"
	"time"

	"github.com/alttpo/snes/asm"
	"github.com/alttpo/snes/mapping/lorom"
)

// The whole OAM table, for the Spectate views
//
// Players send Link's sprites to the players in their room (sprites.go), which is all a player's game draws of them.
// A Spectate view of a player shows their screen, though: their enemies, NPCs, items on the floor and everything else
// the game drew too. That is the game's whole OAM table, which only the views want, so it costs nothing unless someone
// watches:
//
//   - Watching: o2 tells the server which players its views show (set-watching, net.go's tickWatch), and the server
//     tells each player how many clients watch it (watched, and in its echo-replies; see o2-server's p5watch.go).
//   - The patch copies the OAM buffer ($0800-$09FF, and the extended attributes $0A20-$0A9F, one byte per entry) to
//     SRAM (fullOAMAddr) every frame after the module drew it and before o2 draws the remote players into it, only
//     while o2 sets gateFullOAM: while the local player is watched, or a view of its own shows it. o2 reads the copy
//     only then (3 reads of fullOAMReadSize bytes).
//   - MsgOAM: the scroll offsets the entries were drawn with (BG2's less the shake, as Link's sprites are sent with),
//     the 4 sprite sheets in OBJ name table 1 ($7EC2FC-$7EC2FF: which sheets InitializeTilesets loads depends on the
//     areas before, since a sprite set keeps the last sheet where it has none), then the entries on screen (Y not $F0,
//     which ClearOAMBuffer leaves), 5 bytes each as in MsgSprites: x, y, chr, attributes, (size << 1) | x bit 8. It
//     goes with the sprite palettes its entries use, when they changed, and the item selected ($0202, which the copy
//     has too) for the views' HUD as a WRAM message (MsgWRAM, which alttpo skips) when it changed, in one
//     packet to the watchers alone (broadcast-watchers, relayed as relay-all), when it changes and every
//     fullOAMRefresh frames. alttpo never watches, so never receives it.
//   - A view of the local player decodes the packet into spectateSelf without sending it (see spectate.go): watching
//     oneself costs no bandwidth.
//
// Views draw a watched player's OAM table in place of their Link sprites while it's fresh (spectate's
// drawPlayersOver): Link's and the follower's chrs by the player's chr bindings, $40-$FF from the common sprite chrs,
// and name table 1 from the sheets the message names, decompressed from the ROM (Hub.SetSpriteSheets).

const (
	// fullOAMAddr is where the patch copies the OAM table to, in the free SRAM after the SRAM stub:
	fullOAMAddr = uint32(0x707C20)
	// layout of the copy: the OAM buffer's 128 entries of x, y, chr, attributes, then the extended attributes, one
	// byte per entry (size << 1 | x bit 8), then the scroll offsets they were drawn with (x, y), the sprite sheets of
	// name table 1 (sprite_gfx_subset_0..3), the item selected ($0202, and $0203) for the views' HUD, a count of
	// the copies, then the standing items' graphics slots of the door and overworld randomizers
	// (underworldmap.DropSlotsWRAM, which views draw those items' chrs from; see underworldmap/dropgfx.go), then the
	// randomizers' shop (ShopId and ShopType, underworldmap.ShopIDWRAM) and the first fullOAMShopEntries entries of the
	// item graphics they queue for the NMI (ItemGFXStack, then ItemTargetStack), which views draw the shop's items'
	// chrs from (see underworldmap/shopgfx.go):
	fullOAMEntries = 0
	fullOAMExt     = fullOAMEntries + 0x200
	fullOAMScroll  = fullOAMExt + 0x80
	fullOAMSheets  = fullOAMScroll + 4
	fullOAMItem    = fullOAMSheets + 4
	fullOAMCount   = fullOAMItem + 2
	fullOAMDrops   = fullOAMCount + 1
	fullOAMShop    = fullOAMDrops + underworldmap.DropSlotsMax
	fullOAMSources = fullOAMShop + 2
	fullOAMTargets = fullOAMSources + 2*fullOAMShopEntries
	// then dma_var6 and dma_var7 ($0AE8, $0AEA) and the sprites' states and types ($0DD0..$0E2F), for the NPCs that
	// draw with the follower's chrs while the player has no follower (see npcFollower):
	fullOAMNPCDMA  = fullOAMTargets + 2*fullOAMShopEntries
	fullOAMSprites = fullOAMNPCDMA + 2
	fullOAMSize    = fullOAMSprites + fullOAMSpritesSize
	// fullOAMSprites holds $0DD0..$0E2F, the states ($0DD0) and the types ($0E20) of the 16 sprites:
	fullOAMSpritesWRAM = 0x0DD0
	fullOAMSpritesSize = 0x60
	// fullOAMShopEntries is how many of the stacks' entries the copy has: a shop's items are the first ones the room
	// queues as it loads:
	fullOAMShopEntries = 8
	// spriteSheetsWRAM is sprite_gfx_subset_0..3, the sheets InitializeTilesets loaded into name table 1:
	spriteSheetsWRAM = 0x7EC2FC
	// o2 reads it in reads of at most fullOAMReadSize bytes:
	fullOAMReadSize = 0xFF
	// fullOAMRefresh is how often an unchanged OAM table is sent again, in frames: views draw it for
	// spectate's oamStale (600 ms), several times this with lag frames and delays:
	fullOAMRefresh = 8
	// fullOAMPaletteRefresh is how often the palettes it uses are sent again:
	fullOAMPaletteRefresh = 64
	// fullOAMCopyCycles is the time check's budget for the copy (lagcheck.go), in cycles of 8 master clocks: the DMAs
	// of 785 bytes take 785 of them (8 master clocks a byte), which the test emulator doesn't count, and the rest about
	// 390 (lagcheck_test.go):
	fullOAMCopyCycles = 1200
)

// the copy is between the SRAM stub and the patch signature:
const _ = fullOAMAddr - sramStubEnd
const _ = patchSignatureAddr - (fullOAMAddr + fullOAMSize)

// fullOAMPak is the FX Pak Pro address of the copy:
var fullOAMPak = func() uint32 {
	pak, err := lorom.BusAddressToPak(fullOAMAddr)
	if err != nil {
		panic(err)
	}
	return pak
}()

// emitFullOAMCopy copies the OAM buffer to fullOAMAddr with DMA channel 5 from the WRAM port, as emitLinkOAMCopy does,
// with the scroll offsets, the sprite sheets, the standing items' graphics slots, the shop's item graphics, the sprite
// table's states and types and dma_var6/7, and counts the copy. Called with A and X 8-bit; leaves them so. About 1170
// cycles with its time check (see fullOAMCopyCycles); 12 for the gate test while the gate is off (cycles_test.go).
func emitFullOAMCopy(a *asm.Emitter) {
	a.Comment("copy the OAM buffer and its extended attributes to SRAM for the players watching (see fulloam.go):")
	a.PHP()
	a.PHB()
	a.Comment("DB = this bank: the IO registers, WRAM $0000..$1FFF:")
	a.PHK()
	a.PLB()
	a.REP(0x20)
	a.SEP(0x10)
	a.Comment("the scroll offsets the entries were drawn with, BG2's less the shake:")
	a.LDA_abs(0x00E2)
	a.SEC()
	a.SBC_abs(0x011A)
	a.STA_long(fullOAMAddr + fullOAMScroll)
	a.LDA_abs(0x00E8)
	a.SEC()
	a.SBC_abs(0x011C)
	a.STA_long(fullOAMAddr + fullOAMScroll + 2)
	a.Comment("the sprite sheets of name table 1:")
	a.LDA_long(spriteSheetsWRAM)
	a.STA_long(fullOAMAddr + fullOAMSheets)
	a.LDA_long(spriteSheetsWRAM + 2)
	a.STA_long(fullOAMAddr + fullOAMSheets + 2)
	a.Comment("the item selected, which the HUD shows:")
	a.LDA_abs(spectate.HUDItemOffs)
	a.STA_long(fullOAMAddr + fullOAMItem)
	a.Comment("B bus $2180 (WMDATA) to the A bus, the entries then the extended attributes, contiguous in SRAM:")
	a.LDA_imm16_w(0x8080)
	a.STA_abs(0x4350)
	a.LDA_imm16_w(uint16((fullOAMAddr + fullOAMEntries) & 0xFFFF))
	a.STA_abs(0x4352)
	a.LDX_imm8_b(uint8(fullOAMAddr >> 16))
	a.STX_abs(0x4354)
	a.LDX_imm8_b(0x00)
	a.STX_abs(0x2183)
	a.LDA_imm16_w(0x0800)
	a.STA_abs(0x2181)
	a.LDA_imm16_w(0x0200)
	a.STA_abs(0x4355)
	a.LDX_imm8_b(0x20)
	a.STX_abs(0x420B)
	a.LDA_imm16_w(0x0A20)
	a.STA_abs(0x2181)
	a.LDA_imm16_w(0x0080)
	a.STA_abs(0x4355)
	a.STX_abs(0x420B)
	a.Comment("the standing items' graphics slots (DynamicDropGFXSlots), after the count:")
	a.LDA_imm16_w(underworldmap.DropSlotsWRAM)
	a.STA_abs(0x2181)
	a.LDA_imm16_w(uint16((fullOAMAddr + fullOAMDrops) & 0xFFFF))
	a.STA_abs(0x4352)
	a.LDA_imm16_w(underworldmap.DropSlotsMax)
	a.STA_abs(0x4355)
	a.STX_abs(0x420B)
	a.Comment("the randomizers' shop, ShopId and ShopType, from WRAM bank $7F:")
	a.LDA_imm16_w(uint16(underworldmap.ShopIDWRAM & 0xFFFF))
	a.STA_abs(0x2181)
	a.LDX_imm8_b(0x01)
	a.STX_abs(0x2183)
	a.LDA_imm16_w(uint16((fullOAMAddr + fullOAMShop) & 0xFFFF))
	a.STA_abs(0x4352)
	a.LDA_imm16_w(2)
	a.STA_abs(0x4355)
	a.LDX_imm8_b(0x20)
	a.STX_abs(0x420B)
	a.Comment("the item graphics queued for the NMI, ItemGFXStack then ItemTargetStack, from WRAM bank $7E:")
	a.LDX_imm8_b(0x00)
	a.STX_abs(0x2183)
	a.LDX_imm8_b(0x20)
	for _, w := range []struct{ from, to uint32 }{
		{underworldmap.ItemGFXStackWRAM, fullOAMSources},
		{underworldmap.ItemTargetStackWRAM, fullOAMTargets},
	} {
		a.LDA_imm16_w(uint16(w.from & 0xFFFF))
		a.STA_abs(0x2181)
		a.LDA_imm16_w(uint16((fullOAMAddr + w.to) & 0xFFFF))
		a.STA_abs(0x4352)
		a.LDA_imm16_w(2 * fullOAMShopEntries)
		a.STA_abs(0x4355)
		a.STX_abs(0x420B)
	}
	a.Comment("the sprites' states and types, for the NPCs drawn with the follower's chrs:")
	a.LDA_imm16_w(fullOAMSpritesWRAM)
	a.STA_abs(0x2181)
	a.LDA_imm16_w(uint16((fullOAMAddr + fullOAMSprites) & 0xFFFF))
	a.STA_abs(0x4352)
	a.LDA_imm16_w(fullOAMSpritesSize)
	a.STA_abs(0x4355)
	a.STX_abs(0x420B)
	a.SEP(0x20)
	a.Comment("dma_var6 and dma_var7, which the follower's chrs are uploaded from:")
	a.LDA_abs(0x0AE8)
	a.STA_long(fullOAMAddr + fullOAMNPCDMA)
	a.LDA_abs(0x0AEA)
	a.STA_long(fullOAMAddr + fullOAMNPCDMA + 1)
	a.LDA_long(fullOAMAddr + fullOAMCount)
	a.INC()
	a.STA_long(fullOAMAddr + fullOAMCount)
	a.PLB()
	a.PLP()
}

// fullOAMState is the local player's OAM table as last read, and what was last sent of it.
type fullOAMState struct {
	buf [fullOAMSize]byte
	// fresh is set when the last part of a read arrived:
	fresh bool

	sent changeSender
	// audience is who it last went to: the watchers' count, and +1 for a view of the local player's own:
	audience int
	// the palettes last sent with it, and frames since they were all sent:
	palettes      [8][32]byte
	paletteSent   [8]bool
	paletteFrames int
	// the item selected last sent with it, if itemSent:
	item     uint8
	itemSent bool
	// the standing items' graphics slots last sent with it, if dropsSent:
	drops     [underworldmap.DropSlotsMax]byte
	dropsSent bool
	// the shop's items' graphics last sent with it, if shopSent:
	shop     [2 * underworldmap.ShopItemsMax]uint16
	shopSent bool
}

// fullOAMWanted reports whether the patch should copy the OAM table: while other clients watch the local player, or a
// view of its own shows it.
func (g *Game) fullOAMWanted() bool {
	return g.watchedRemotely() || g.spectatesSelf()
}

// enqueueFullOAMReads adds the reads of the OAM table's copy while the patch makes it.
func (g *Game) enqueueFullOAMReads(q []snes.Read) []snes.Read {
	r := &g.runTiming
	if !r.gatesOK || r.gates&gateFullOAM == 0 || !g.fullOAMWanted() {
		return q
	}
	for o := 0; o < fullOAMSize; o += fullOAMReadSize {
		n := min(fullOAMReadSize, fullOAMSize-o)
		q = g.readEnqueue(q, fullOAMPak+uint32(o), n, nil)
	}
	return q
}

// readFullOAMResponse keeps a part of the OAM table's copy from an SRAM read response; the table is fresh once its
// last part arrived.
func (g *Game) readFullOAMResponse(rsp snes.Response) {
	o := int(rsp.Address) - int(fullOAMPak)
	if o < 0 || o >= fullOAMSize || o%fullOAMReadSize != 0 || o+len(rsp.Data) > fullOAMSize {
		return
	}
	s := &g.fullOAM
	copy(s.buf[o:], rsp.Data)
	if o+len(rsp.Data) == fullOAMSize {
		s.fresh = true
	}
}

// fullOAMEntry is an OAM entry as MsgOAM sends it: x, y, chr, attributes, (size << 1) | x bit 8.
type fullOAMEntry [5]uint8

// fullOAMEntries returns the entries of the copy in buf that are on screen.
func fullOAMEntriesOf(buf []byte) (entries []fullOAMEntry) {
	for i := 0; i < 0x80; i++ {
		e := buf[fullOAMEntries+i*4:]
		if e[1] == 0xF0 {
			continue
		}
		entries = append(entries, fullOAMEntry{e[0], e[1], e[2], e[3], buf[fullOAMExt+i] & 0x03})
	}
	return
}

// SerializeOAM writes MsgOAM: the scroll offsets, the sprite sheets of name table 1, then the entries on screen.
func SerializeOAM(w io.Writer, xoffs, yoffs int16, sheets [4]uint8, entries []fullOAMEntry) error {
	if len(entries) > 0x80 {
		return fmt.Errorf("alttp: %d OAM entries", len(entries))
	}
	b := []byte{byte(MsgOAM)}
	b = binary.LittleEndian.AppendUint16(b, uint16(xoffs))
	b = binary.LittleEndian.AppendUint16(b, uint16(yoffs))
	b = append(b, sheets[:]...)
	b = append(b, uint8(len(entries)))
	for _, e := range entries {
		b = append(b, e[:]...)
	}
	_, err := w.Write(b)
	return err
}

// oamRemote is a player's OAM table as their last MsgOAM had it.
type oamRemote struct {
	entries      []fullOAMEntry
	xoffs, yoffs int16
	sheets       [4]uint8
	received     time.Time
}

// DeserializeOAM reads MsgOAM into p.OAM.
func (g *Game) DeserializeOAM(p *Player, r io.Reader) (err error) {
	var hdr [9]byte
	if _, err = io.ReadFull(r, hdr[:]); err != nil {
		return fmt.Errorf("error deserializing oam: %w", err)
	}
	n := int(hdr[8])
	if n > 0x80 {
		return fmt.Errorf("error deserializing oam: %d entries", n)
	}
	m := oamRemote{
		entries:  make([]fullOAMEntry, n),
		xoffs:    int16(binary.LittleEndian.Uint16(hdr[0:])),
		yoffs:    int16(binary.LittleEndian.Uint16(hdr[2:])),
		sheets:   [4]uint8(hdr[4:8]),
		received: time.Now(),
	}
	for i := range m.entries {
		if _, err = io.ReadFull(r, m.entries[i][:]); err != nil {
			return fmt.Errorf("error deserializing oam: %w", err)
		}
	}
	p.OAM = m
	return nil
}

// sendFullOAM sends the OAM table last read, with the sprite palettes its entries use where they changed, to the
// clients watching the local player when it changed or is due for a refresh, and gives it to a view of the local
// player's own without sending it. Called from sendPackets once per frame.
func (g *Game) sendFullOAM() {
	s := &g.fullOAM
	remote, self := g.watchedRemotely(), g.spectatesSelf()
	if !remote && !self {
		// whoever watches next is new (and the copy stops, so this must come before the freshness check):
		s.audience = 0
	}
	if !s.fresh {
		return
	}
	s.fresh = false
	if !remote && !self {
		return
	}
	// (the patch doesn't copy on a frame it ran late in, and the copy is then the last frame's again; it's still sent
	// when due for a refresh, or views would stop drawing it (OAMFresh) and draw the room's objects in their default
	// poses instead)
	// someone new watching gets the table and its palettes at once:
	audience := g.net.watchers
	if self {
		audience++
	}
	if audience > s.audience {
		s.sent, s.paletteSent, s.itemSent, s.dropsSent, s.shopSent = changeSender{}, [8]bool{}, false, false, false
	}
	s.audience = audience

	entries := fullOAMEntriesOf(s.buf[:])
	xoffs := int16(binary.LittleEndian.Uint16(s.buf[fullOAMScroll:]))
	yoffs := int16(binary.LittleEndian.Uint16(s.buf[fullOAMScroll+2:]))
	sheets := [4]uint8(s.buf[fullOAMSheets : fullOAMSheets+4])
	item := s.buf[fullOAMItem]
	h := fnv.New64a()
	_, _ = h.Write(s.buf[fullOAMScroll : fullOAMItem+1])
	drops := [underworldmap.DropSlotsMax]byte(s.buf[fullOAMDrops:])
	if g.dropSlotsOK {
		_, _ = h.Write(drops[:])
	}
	shop := g.shopUploads(s.buf[:])
	if g.shopGfxOK {
		for _, v := range shop {
			_, _ = h.Write([]byte{uint8(v), uint8(v >> 8)})
		}
	}
	var used [8]bool
	for _, e := range entries {
		_, _ = h.Write(e[:])
		used[e[3]>>1&7] = true
	}
	ls := &g.linkSprites
	for k := range used {
		if used[k] {
			_, _ = h.Write(ls.palettes[k][:])
		}
	}
	if !g.changeDue(&s.sent, h.Sum64(), fullOAMRefresh) {
		return
	}

	s.paletteFrames++
	refresh := s.paletteFrames >= fullOAMPaletteRefresh
	if refresh {
		s.paletteFrames = 0
	}
	var send [8]bool
	for k := range used {
		if used[k] && (refresh || !s.paletteSent[k] || s.palettes[k] != ls.palettes[k]) {
			send[k] = true
			s.palettes[k], s.paletteSent[k] = ls.palettes[k], true
		}
	}
	m := g.makeBroadcastMessage()
	_ = m.add(func(w io.Writer) error { return g.SerializeSpritePalettes(w, send) })
	if refresh || !s.itemSent || s.item != item {
		// the item selected, for the views' HUD, as a WRAM value (which alttpo skips, as it does all but the crystal
		// switch's):
		s.item, s.itemSent = item, true
		_ = m.add(func(w io.Writer) error { return SerializeWRAMValue(w, spectate.HUDItemOffs, uint16(item)) })
	}
	if g.dropSlotsOK && (refresh || !s.dropsSent || s.drops != drops) {
		// the standing items' graphics slots, for the views to draw those items' chrs (underworldmap.DropGfx), as WRAM
		// values too:
		s.drops, s.dropsSent = drops, true
		var v [underworldmap.DropSlotsMax]uint16
		for i, b := range drops {
			v[i] = uint16(b)
		}
		_ = m.add(func(w io.Writer) error { return SerializeWRAMValues(w, underworldmap.DropSlotsWRAM, v[:]) })
	}
	if g.shopGfxOK && (refresh || !s.shopSent || s.shop != shop) {
		// the graphics of the shop's items, for the views to draw their chrs (underworldmap.DropGfx's Upload), as WRAM
		// values at keys of their own (spectate.ShopGfxKey):
		s.shop, s.shopSent = shop, true
		_ = m.add(func(w io.Writer) error { return SerializeWRAMValues(w, spectate.ShopGfxKey, shop[:]) })
	}
	if err := m.add(func(w io.Writer) error { return SerializeOAM(w, xoffs, yoffs, sheets, entries) }); err != nil {
		g.log.Printf("alttp: oam: %v\n", err)
		return
	}
	if remote {
		g.sendWatchers(m.Bytes(), m.segs)
	}
	if self {
		g.spectateSelfSent(nil, m.Bytes())
	}
}

// shopUploads returns the source and target of each of the randomizer's shop's items' graphics (see
// underworldmap/shopgfx.go), from the OAM table's copy buf, as spectate.ShopGfxKey sends them: the sources, then the
// targets; all 0 unless the local player is in the shop that queued them.
func (g *Game) shopUploads(buf []byte) (v [2 * underworldmap.ShopItemsMax]uint16) {
	if !g.shopGfxOK {
		return
	}
	id, shopType := buf[fullOAMShop], buf[fullOAMShop+1]
	loc := g.local.Location
	if shopType == 0xFF || loc&0x010000 == 0 || !g.shopGfx.InShop(g.rom.Contents, id, uint16(loc)) {
		return
	}
	var sources, targets [fullOAMShopEntries]uint16
	for i := range sources {
		sources[i] = binary.LittleEndian.Uint16(buf[fullOAMSources+2*i:])
		targets[i] = binary.LittleEndian.Uint16(buf[fullOAMTargets+2*i:])
	}
	src, target := g.shopGfx.ShopUploads(shopType, sources[:], targets[:])
	copy(v[:], src[:])
	copy(v[underworldmap.ShopItemsMax:], target[:])
	return
}

// sendWatchers sends a game packet to the clients watching the local player (broadcast-watchers).
func (g *Game) sendWatchers(data []byte, segs []int) {
	c := g.client
	if c == nil || !c.IsConnected() || g.spectating() || g.local.Index() < 0 {
		return
	}
	pkt := protocol05.MakeBroadcastWatchers(data)
	g.recordSent("watchers", false, data, segs, len(pkt)+udpIPv4Overhead)
	c.Write() <- pkt
}

// SerializeWRAMValue writes a WRAM message (MsgWRAM) of one value at offs, with no timestamp.
func SerializeWRAMValue(w io.Writer, offs uint16, value uint16) error {
	return SerializeWRAMValues(w, offs, []uint16{value})
}

// SerializeWRAMValues writes a WRAM message (MsgWRAM) of values at offs, offs+1 and on, with no timestamps.
func SerializeWRAMValues(w io.Writer, offs uint16, values []uint16) error {
	b := make([]byte, 4, 4+6*len(values))
	b[0], b[1] = uint8(MsgWRAM), uint8(len(values))
	binary.LittleEndian.PutUint16(b[2:], offs)
	for _, v := range values {
		b = append(b, 0, 0, 0, 0, uint8(v), uint8(v>>8))
	}
	_, err := w.Write(b)
	return err
}
