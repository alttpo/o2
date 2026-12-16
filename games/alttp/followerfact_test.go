package alttp

import (
	"bytes"
	"encoding/binary"
	"github.com/alttpo/snes/emulator"
	"o2/snes"
	"o2/util/bsnesheadless"
	"os"
	"testing"
)

// TestFollowerFact_MatchesGame builds the follower graphics fact (fact 0x01) and compares each follower's part with what
// the game's LoadFollowerGraphics builds in WRAM for that follower, run in the CPU emulator against a real ROM.
//
// The ROMs are not part of the repository; see TestSwordShieldGfx_MatchesGame.
func TestFollowerFact_MatchesGame(t *testing.T) {
	for _, tc := range []struct {
		name, env, path string
		routine         uint32
	}{
		{"US", "O2_TEST_ROM_US", "../../../alttp-us.sfc", romFollowerGfxUS},
		{"JP", "O2_TEST_ROM_JP", "../../../alttp-jp.sfc", romFollowerGfxJP},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := os.Getenv(tc.env)
			if path == "" {
				path = tc.path
			}
			contents, err := os.ReadFile(path)
			if err != nil {
				t.Skipf("no %s ROM available (set %s): %v", tc.name, tc.env, err)
			}
			rom, err := snes.NewROM(path, contents)
			if err != nil {
				t.Fatal(err)
			}
			g := NewGame(rom)
			fact, err := g.buildFollowerFact()
			if err != nil {
				t.Fatal(err)
			}
			if len(fact) != followerFactSize {
				t.Fatalf("fact is %d bytes; expected %d", len(fact), followerFactSize)
			}

			sys := &emulator.System{}
			if err = sys.CreateEmulator(); err != nil {
				t.Fatal(err)
			}
			copy(sys.ROM[:], contents)
			stub := []byte{
				0x18, 0xFB, // CLC; XCE
				0xC2, 0x30, // REP #$30
				0xA2, 0xFF, 0x01, // LDX #$01FF
				0x9A,             // TXS
				0xA9, 0x00, 0x00, // LDA #$0000
				0x5B,       // TCD
				0xE2, 0x30, // SEP #$30
				0x22, uint8(tc.routine), uint8(tc.routine >> 8), uint8(tc.routine >> 16), // JSL LoadFollowerGraphics
			}
			for f := 0; f < followerCount; f++ {
				sys.WRAM[0xF3CC] = uint8(f)
				clear(sys.WRAM[followerGfxWRAM : followerGfxWRAM+followerGfxSize])
				copy(sys.WRAM[0x1F00:], stub)
				sys.CPU.Reset()
				sys.SetPC(0x001F00)
				if !sys.RunUntil(0x001F00+uint32(len(stub)), 50_000_000) {
					t.Fatalf("follower %#02x: LoadFollowerGraphics did not return; PC=$%06x", f, sys.GetPC())
				}
				game := sys.WRAM[followerGfxWRAM : followerGfxWRAM+followerGfxSize]
				ours := fact[f*followerGfxSize : (f+1)*followerGfxSize]
				if bytes.Equal(game, make([]byte, followerGfxSize)) {
					t.Errorf("follower %#02x: the game built nothing", f)
				}
				for i := 0; i < followerGfxSize; i += 32 {
					if !bytes.Equal(game[i:i+32], ours[i:i+32]) {
						t.Errorf("follower %#02x: tile at WRAM $%04x differs:\n game % x\n fact % x", f, followerGfxWRAM+i, game[i:i+32], ours[i:i+32])
						break
					}
				}
			}
		})
	}
}

// The randomizer ROMs are JP-based: LoadFollowerGraphics is found there too, with its table in the FastROM bank.
func TestFollowerFact_Randomizer(t *testing.T) {
	path := "alttpr - NoGlitches-standard-ganon_ry08z8Q5y5.sfc"
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("no randomizer ROM available: %v", err)
	}
	rom, err := snes.NewROM(path, contents)
	if err != nil {
		t.Fatal(err)
	}
	g := NewGame(rom)
	r, err := g.findFollowerGfxRoutine()
	if err != nil {
		t.Fatal(err)
	}
	if r.gfxOffsets != 0x80D447 {
		t.Errorf("gfx offsets at $%06x; expected $80D447", r.gfxOffsets)
	}
	if _, err = g.buildFollowerFact(); err != nil {
		t.Fatal(err)
	}
}

func TestFollowerFactTile(t *testing.T) {
	for _, tc := range []struct {
		follower, dma uint8
		want          uint16
	}{
		{0x00, 0x20, noFactTile},
		{0x01, 0x00, 32},
		{0x01, 0x20, 34},
		{0x06, 0xE0, 6*32 + 14},
		{0x0D, 0x60, 13*32 + 6},
		{0x0E, 0x20, noFactTile},
		{0x01, 0x10, 33},
		{0x01, 0x08, noFactTile},
		{0x01, 0xF0, noFactTile},
	} {
		if got := followerFactTile(tc.follower, tc.dma); got != tc.want {
			t.Errorf("followerFactTile(%#02x, %#02x) = %#x; want %#x", tc.follower, tc.dma, got, tc.want)
		}
	}
}

// Zelda in the sanctuary has no follower but draws with the follower's chrs, from the graphics her SpritePrep had
// LoadFollowerGraphics build for Zelda: the chrs npcFollower and bindFollowerChrs bind from the sprite table and
// dma_var6/7 are the ones the NMI uploads to VRAM. Needs bsnes-headless and a save next to the repository.
func TestNPCFollowerChrs_MatchGame(t *testing.T) {
	const romPath = "../../../alttp-us.sfc"
	if _, err := os.Stat("../../../alttp-us.srm"); err != nil {
		t.Skip(err)
	}
	contents, err := os.ReadFile(romPath)
	if err != nil {
		t.Skip(err)
	}
	rom, err := snes.NewROM("alttp-us.sfc", contents)
	if err != nil {
		t.Fatal(err)
	}
	fact, err := NewGame(rom).buildFollowerFact()
	if err != nil {
		t.Fatal(err)
	}
	emu := bsnesheadless.Start(t, "../../../bsnes-as/bsnes/out/bsnes-headless", romPath, "--sram=../../../alttp-us.srm")
	emu.ScriptLoad()
	emu.ALTTPPlaying()
	// Zelda waits in the sanctuary once she was brought there (progress flag 4), without a follower:
	emu.Do("write $7ef3c6 %02x", emu.Read(0x7EF3C6, 1)[0]|4)
	emu.Do("write $7ef3cc 00")
	emu.Do("write $7e010e 02")
	emu.Do("write $7e010c 06")
	emu.Do("write $7e0011 00")
	emu.Do("write $7e00b0 00")
	emu.Do("write $7e0010 0f")
	emu.ALTTPWaitPlaying()
	emu.Do("frame 30")
	if room := emu.U16(0x7E00A0); room != 0x12 {
		t.Fatalf("in room $%03x, not the sanctuary", room)
	}
	f := npcFollower(emu.Read(0x7E0DD0, fullOAMSpritesSize), emu.Read(0x7E040C, 1)[0])
	if f != 0x01 {
		t.Fatalf("npcFollower = %#02x; want Zelda's", f)
	}
	var tiles [0x40]uint16
	for i := range tiles {
		tiles[i] = noFactTile
	}
	bindFollowerChrs(&tiles, f, [2]uint8{emu.Read(0x7E0AE8, 1)[0], emu.Read(0x7E0AEA, 1)[0]})
	// the next frame's NMI uploads them:
	emu.Do("frame 1")
	vram := emu.VRAM(0x4000, 0x400)
	for _, c := range []int{0x20, 0x21, 0x22, 0x23, 0x30, 0x31, 0x32, 0x33} {
		if tiles[c] == noFactTile {
			t.Errorf("chr $%02x not bound", c)
			continue
		}
		o := int(tiles[c]) * 32
		for w := 0; w < 16; w++ {
			if binary.LittleEndian.Uint16(fact[o+w*2:]) != vram[c*16+w] {
				t.Errorf("chr $%02x: bound to tile %d of fact 0x01, which differs from VRAM", c, tiles[c])
				break
			}
		}
	}
}

func TestNPCFollower(t *testing.T) {
	sprites := func(state, typ uint8) []byte {
		b := make([]byte, fullOAMSpritesSize)
		b[3], b[0x50+3] = state, typ
		return b
	}
	for _, tc := range []struct {
		state, typ, dungeon, want uint8
	}{
		{0x09, npcZelda, 0, 0x01},
		{0x09, npcOldMan, 0, 0x04},
		{0x09, npcBlindMaiden, 22, 0x06},
		{0x09, npcCrystalMaiden, crystalMaidenZeldaDungeon, 0x01},
		{0x09, npcCrystalMaiden, 20, 0x06},
		{0x00, npcZelda, 0, 0},
		{0x09, 0x73, 0, 0},
	} {
		if got := npcFollower(sprites(tc.state, tc.typ), tc.dungeon); got != tc.want {
			t.Errorf("npcFollower(state %#02x, type %#02x, dungeon %d) = %#02x; want %#02x", tc.state, tc.typ, tc.dungeon, got, tc.want)
		}
	}
}

// An NPC drawn with the follower's chrs is in the whole OAM table, not in the sprites o2 sends, so MsgSpriteChrs
// carries the follower's chrs' bindings for it with npcChrs; views drew no Zelda in the sanctuary without them.
func TestSerializeSpriteChrs_NPCChrs(t *testing.T) {
	var tiles [0x40]uint16
	for i := range tiles {
		tiles[i] = noFactTile
	}
	bindFollowerChrs(&tiles, 0x01, [2]uint8{0x00, 0x20})
	// one of Link's sprites, whose chr has no tile here: only the follower's rows can be bound:
	link := []linkSprite{{b: [5]byte{0x80, 0x80, 0x00, 0x00, 0x00}}}
	for _, npc := range []bool{false, true} {
		var w bytes.Buffer
		if err := SerializeSpriteChrs(&w, link, &tiles, npc); err != nil {
			t.Fatal(err)
		}
		p := &Player{}
		if w.Len() > 0 {
			if err := (&Game{}).DeserializeSpriteChrs(p, bytes.NewReader(w.Bytes()[1:])); err != nil {
				t.Fatal(err)
			}
		}
		for _, c := range []int{0x20, 0x21, 0x22, 0x23, 0x30, 0x31, 0x32, 0x33} {
			ch := p.Sprites.chrs[c]
			if ok := ch.ok && ch.fact == factFollowerGraphics && ch.tile == tiles[c]; ok != npc {
				t.Errorf("npcChrs %v: chr $%02x bound %v (%+v); want %v", npc, c, ok, ch, npc)
			}
		}
	}
}
