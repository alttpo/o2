package alttp

import (
	"encoding/binary"
	"encoding/hex"
	"math/rand"
	"o2/snes"
	"os"
	"strings"
	"testing"

	"github.com/alttpo/snes/emulator"
	"github.com/alttpo/snes/mapping/lorom"
)

// TestLinkDMASources_MatchesGame runs the game's PrepareOAMForTransfer in the CPU emulator against real ROMs for many
// poses and compares the DMA source addresses it leaves in $0AC0..$0AD7 with what o2 computes from the pose.
func TestLinkDMASources_MatchesGame(t *testing.T) {
	cases := []struct{ name, env, path string }{
		{"US", "O2_TEST_ROM_US", "../../../alttp-us.sfc"},
		{"JP", "O2_TEST_ROM_JP", "../../../alttp-jp.sfc"},
		{"rando", "ALTTP_RANDO_ROM", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := os.Getenv(tc.env)
			if path == "" {
				path = tc.path
			}
			if path == "" {
				t.Skipf("no %s ROM (set %s)", tc.name, tc.env)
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
			tables, ok := g.findLinkDMATables()
			if !ok {
				t.Fatalf("PrepareOAMForTransfer not found at $%06x", linkDMACodeAddr)
			}

			sys := &emulator.System{}
			if err = sys.CreateEmulator(); err != nil {
				t.Fatal(err)
			}
			copy(sys.ROM[:], contents)
			// PrepareOAMForTransfer is called with JSR from bank $00, with DB = $00:
			stub := []byte{
				0x18, 0xFB, // CLC; XCE
				0xC2, 0x30, // REP #$30
				0xA2, 0xFF, 0x01, // LDX #$01FF
				0x9A,             // TXS
				0xA9, 0x00, 0x00, // LDA #$0000
				0x5B,       // TCD
				0x4B, 0xAB, // PHK; PLB
				0xE2, 0x30, // SEP #$30
				0x20, 0xFC, 0x85, // JSR PrepareOAMForTransfer
			}

			rng := rand.New(rand.NewSource(1))
			for n := 0; n < 2000; n++ {
				var pose [linkOAMCopyPoseSize]byte
				binary.LittleEndian.PutUint16(pose[0:], uint16(rng.Intn(303))*2)
				binary.LittleEndian.PutUint16(pose[2:], uint16(rng.Intn(27))*2)
				binary.LittleEndian.PutUint16(pose[4:], uint16(rng.Intn(27))*2)
				pose[6] = uint8(rng.Intn(256))
				pose[7] = uint8(rng.Intn(8)) * 2
				pose[8] = uint8(rng.Intn(3)) * 2
				pose[9] = uint8(rng.Intn(128))
				copy(sys.WRAM[linkOAMCopyPoseWRAM:], pose[:])
				// $010A, which LDA $0109 reads too:
				sys.WRAM[0x010A] = uint8(rng.Intn(256))

				copy(sys.WRAM[0x1F00:], stub)
				sys.CPU.Reset()
				sys.SetPC(0x001F00)
				if !sys.RunUntil(0x001F00+uint32(len(stub)), 1_000_000) {
					t.Fatalf("PrepareOAMForTransfer did not return; PC=$%06x", sys.GetPC())
				}

				ours, ok := g.linkDMASources(&tables, pose[:])
				if !ok {
					t.Fatalf("pose % x: table entries not in ROM", pose)
				}
				for i := range ours {
					game := binary.LittleEndian.Uint16(sys.WRAM[linkDMASourceWRAM+2*i:])
					if ours[i] != game {
						t.Fatalf("pose % x: $%04x: game $%04x, o2 $%04x", pose, linkDMASourceWRAM+2*i, game, ours[i])
					}
				}
			}
		})
	}
}

// testLinkDMATables is where the test ROM's PrepareOAMForTransfer (writeTestLinkDMA) keeps its tables, in the order
// of linkDMATables' fields. The tests' pose is all zero, so only entry 0 of each is used; aux1 and aux2 are separate
// tables so that the two aux rows can be set apart.
const testLinkDMATables = 0x00_8700

// writeTestLinkDMA writes PrepareOAMForTransfer's code that o2 reads the tables from (linkDMACode) to the test ROM,
// with its tables at testLinkDMATables.
func writeTestLinkDMA(rom *snes.ROM) {
	code := linkDMACode
	for i := 0; strings.Contains(code, "????"); i++ {
		a := testLinkDMATables + 2*i
		code = strings.Replace(code, "????", hex.EncodeToString([]byte{uint8(a), uint8(a >> 8)}), 1)
	}
	b, err := hex.DecodeString(code)
	if err != nil {
		panic(err)
	}
	pak, err := lorom.BusAddressToPak(linkDMACodeAddr)
	if err != nil {
		panic(err)
	}
	copy(rom.Slice(pak, uint32(len(b))), b)
}

// setTestLinkDMA makes the test ROM's PrepareOAMForTransfer compute vs for the DMA source addresses from wram on (by
// word), for the tests' pose (all zero): it sets the tables' entries. The addresses the game computes from another
// ($0ACE, $0AD2, $0AC2, $0AC6) must have the values it computes.
func setTestLinkDMA(t testing.TB, g *Game, wram uint16, vs ...uint16) {
	t.Helper()
	table := func(i int) []byte {
		pak, err := lorom.BusAddressToPak(uint32(testLinkDMATables + 2*i))
		if err != nil {
			t.Fatal(err)
		}
		return g.rom.Contents[pak : pak+2]
	}
	get := func(i int) uint16 { return binary.LittleEndian.Uint16(table(i)) }
	put := func(i int, v uint16) { binary.LittleEndian.PutUint16(table(i), v) }
	derived := func(a uint16, i int, add, v uint16) {
		if get(i)+add != v {
			t.Fatalf("setTestLinkDMA: $%04x must be $%04x + $%04x; got $%04x", a, get(i), add, v)
		}
	}
	for k, v := range vs {
		switch a := wram + uint16(2*k); a {
		case 0x0ACC:
			put(0, v)
		case 0x0ACE:
			derived(a, 0, 0x200, v)
		case 0x0AD0:
			put(1, v)
		case 0x0AD2:
			derived(a, 1, 0x200, v)
		case 0x0AD4:
			put(2, v)
		case 0x0AD6:
			put(3, v)
		case 0x0AC0:
			put(4, v)
		case 0x0AC2:
			derived(a, 4, 0x180, v)
		case 0x0AC4:
			put(5, v)
		case 0x0AC6:
			derived(a, 5, 0xC0, v)
		case 0x0AC8:
			// $0ACA keeps its value:
			put(7, get(6)+get(7)-v)
			put(6, v)
		case 0x0ACA:
			put(7, v-get(6))
		default:
			t.Fatalf("setTestLinkDMA: $%04x is not a DMA source address", a)
		}
	}
}
