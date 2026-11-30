package alttp

import (
	"bytes"
	"testing"
)

// The location message carries BG1's and BG3's scroll offsets at its end; one from an older client, without them,
// still decodes, with BGOffsValid false.
func TestLocation_BGOffsets(t *testing.T) {
	g := &Game{}
	src := &Player{Module: 0x07, Location: 0x010012, X: 0x100, Y: 0x200, XOffs: 0x0F00, YOffs: 0x0400,
		BG1XOffs: 0x0F10, BG1YOffs: 0x0408, BG3XOffs: 0x0003, BG3YOffs: 0x0004}
	var b bytes.Buffer
	_ = g.SerializeLocation(src, &b)
	msg := b.Bytes()[1:]

	p := &Player{shadow: true}
	if err := g.DeserializeLocation(p, bytes.NewReader(msg)); err != nil {
		t.Fatal(err)
	}
	if !p.BGOffsValid || p.BG1XOffs != 0x0F10 || p.BG1YOffs != 0x0408 || p.BG3XOffs != 3 || p.BG3YOffs != 4 ||
		p.XOffs != 0x0F00 {
		t.Errorf("decoded %+v", p)
	}

	old := &Player{shadow: true}
	if err := g.DeserializeLocation(old, bytes.NewReader(msg[:len(msg)-8])); err != nil {
		t.Fatal(err)
	}
	if old.BGOffsValid || old.XOffs != 0x0F00 || old.Location != 0x010012 {
		t.Errorf("an older client's location decoded as %+v", old)
	}
}

// BG1's and BG3's scroll offsets go as location changes (mask bits $10-$80) after the others, so that older clients,
// which read the first four, read those right.
func TestSend_BGOffsetsAsLocationChanges(t *testing.T) {
	setupTestLogger(t)
	var f []gameSyncTestFrame
	dungeon := func(t testing.TB, gs [2]gameSync) {
		for _, g := range gs {
			g.e.WRAM[0x10] = 0x07
			g.e.WRAM[0x1B] = 1
		}
	}
	for i := 0; i < 80; i++ {
		f = append(f, gameSyncTestFrame{preFrame: dungeon})
	}
	f[70].preFrame = func(t testing.TB, gs [2]gameSync) {
		dungeon(t, gs)
		gs[0].e.WRAM[0xE0] += 0x10
		gs[0].e.WRAM[0xE4] = 0x22
		gs[0].e.WRAM[0xEA] = 0x33
	}
	f[79].postFrame = func(t testing.TB, gs [2]gameSync) {
		remote := gs[1].g.RemotePlayers()
		if len(remote) != 1 {
			t.Fatalf("expected one remote player; got %d", len(remote))
		}
		l, p := gs[0].g.local, remote[0]
		if !p.BGOffsValid || p.BG1XOffs != l.BG1XOffs || p.BG3XOffs != 0x22 || p.BG3YOffs != 0x33 {
			t.Errorf("BG offsets received (%v) BG1 x %#04x BG3 (%#04x, %#04x); sent BG1 x %#04x", p.BGOffsValid,
				p.BG1XOffs, p.BG3XOffs, p.BG3YOffs, l.BG1XOffs)
		}
		if l.BG1XOffs-l.XOffs != 0x10 {
			t.Errorf("BG1 %#04x and BG2 %#04x apart by other than $10", l.BG1XOffs, l.XOffs)
		}
	}
	tc := newGameSyncTestCase("VT test", f)
	tc.runGameSyncTest(t)
}
