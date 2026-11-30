package underworldmap

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

// renderGolden is the file of the hash of every room and area image of each test ROM. Set UPDATE_RENDER_GOLDEN=1 to
// write it from the current renderer, after checking the images by eye.
const renderGolden = "testdata/render_golden.txt"

// renderHashes draws every room and area of rom and returns "rom kind number hash" lines, sorted.
func renderHashes(t *testing.T, name string, rom []byte) []string {
	var mu sync.Mutex
	var lines []string
	add := func(kind string, n int, img *image.NRGBA) {
		sum := sha256.Sum256(img.Pix)
		mu.Lock()
		lines = append(lines, fmt.Sprintf("%s %s %03x %s", name, kind, n, hex.EncodeToString(sum[:8])))
		mu.Unlock()
	}
	if _, err := Generate(rom, Options{NoImage: true, OnRoom: func(r *Room, img *image.NRGBA) {
		add("room", int(r.Room), img)
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := GenerateOverworld(rom, OverworldOptions{OnArea: func(a *Area, img *image.NRGBA) {
		add("area", int(a.Area), img)
	}}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	return lines
}

// TestRenderGolden checks that every room and area image of each test ROM present is the same as when the golden
// file was written.
func TestRenderGolden(t *testing.T) {
	var got []string
	for _, path := range testROMs {
		rom, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		got = append(got, renderHashes(t, strings.ReplaceAll(filepath.Base(path), " ", "_"), rom)...)
	}
	if len(got) == 0 {
		t.Skip("no test ROMs")
	}
	if os.Getenv("UPDATE_RENDER_GOLDEN") != "" {
		if err := os.MkdirAll(filepath.Dir(renderGolden), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(renderGolden, []byte(strings.Join(got, "\n")+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %d hashes", len(got))
		return
	}
	b, err := os.ReadFile(renderGolden)
	if err != nil {
		t.Fatal(err)
	}
	want := make(map[string]string)
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if i := strings.LastIndexByte(l, ' '); i > 0 {
			want[l[:i]] = l[i+1:]
		}
	}
	diffs := 0
	for _, l := range got {
		i := strings.LastIndexByte(l, ' ')
		key, hash := l[:i], l[i+1:]
		w, ok := want[key]
		if !ok {
			// a ROM that wasn't present when the file was written:
			continue
		}
		if w != hash {
			diffs++
			if diffs <= 20 {
				t.Errorf("%s: hash %s, golden %s", key, hash, w)
			}
		}
	}
	if diffs > 20 {
		t.Errorf("%d images differ", diffs)
	}
}
