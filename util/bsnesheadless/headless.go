// Package bsnesheadless drives bsnes-headless (the bsnes-as repository's target-headless) for tests: a real SNES
// running a ROM, one command per line on stdin, answered on stdout. See its README for the commands.
package bsnesheadless

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Emu is a running bsnes-headless.
type Emu struct {
	t   testing.TB
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
}

// Start runs binary with rom and the extra arguments, or skips the test if the binary or the ROM aren't there. It is
// stopped when the test ends, by its own PID.
func Start(t testing.TB, binary, rom string, args ...string) *Emu {
	t.Helper()
	for _, p := range []string{binary, rom} {
		if _, err := os.Stat(p); err != nil {
			t.Skip(err)
		}
	}
	e := &Emu{t: t, cmd: exec.Command(binary, append(args, rom)...)}
	var err error
	if e.in, err = e.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	stdout, err := e.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	e.out = bufio.NewReader(stdout)
	if err = e.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = e.in.Close()
		done := make(chan struct{})
		go func() { _ = e.cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = e.cmd.Process.Kill()
		}
	})
	e.answer(nil)
	return e
}

// answer reads up to the command's answer, collecting the text of the log lines before it into logs.
func (e *Emu) answer(logs *[]string) string {
	for {
		line, err := e.out.ReadString('\n')
		if err != nil {
			e.t.Fatalf("bsnes-headless: %v", err)
		}
		line = strings.TrimRight(line, "\n")
		switch {
		case strings.HasPrefix(line, "log "):
			if f := strings.SplitN(line, " ", 4); len(f) == 4 && logs != nil {
				*logs = append(*logs, f[3])
			}
		case line == "ok" || strings.HasPrefix(line, "ok "):
			return strings.TrimPrefix(strings.TrimPrefix(line, "ok"), " ")
		case strings.HasPrefix(line, "err "):
			e.t.Fatalf("bsnes-headless: %s", line)
		}
	}
}

// Do runs a command and returns its result.
func (e *Emu) Do(format string, args ...any) string {
	if _, err := fmt.Fprintf(e.in, format+"\n", args...); err != nil {
		e.t.Fatal(err)
	}
	return e.answer(nil)
}

// Exec runs AngelScript statements (a script must be loaded, see ScriptLoad) and returns what they printed with
// message(), a line each.
func (e *Emu) Exec(statements string) (lines []string) {
	if _, err := fmt.Fprintf(e.in, "exec %s\n", statements); err != nil {
		e.t.Fatal(err)
	}
	e.answer(&lines)
	return
}

// ScriptLoad loads an empty script, for Exec to run in.
func (e *Emu) ScriptLoad() {
	p := e.t.TempDir() + "/empty.as"
	if err := os.WriteFile(p, []byte("void init() {}\n"), 0644); err != nil {
		e.t.Fatal(err)
	}
	e.Do("script-load %s", p)
}

// Read reads n bytes of the bus.
func (e *Emu) Read(addr uint32, n int) []byte {
	b, err := hex.DecodeString(e.Do("read $%06x %d", addr, n))
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

func (e *Emu) U16(addr uint32) uint16 { return binary.LittleEndian.Uint16(e.Read(addr, 2)) }

// VRAM reads n words of VRAM from word address addr (a script must be loaded).
func (e *Emu) VRAM(addr, n int) []uint16 {
	words := make([]uint16, 0, n)
	for _, l := range e.Exec(fmt.Sprintf("for (uint k = 0; k < %d; k++) message(fmtHex(ppu::vram[%d + k], 4));", n, addr)) {
		var w uint16
		if _, err := fmt.Sscanf(l, "%x", &w); err == nil {
			words = append(words, w)
		}
	}
	return words
}

// ALTTPPlaying runs ALTTP from its title screen into the first file, pressing A through dialogs, until the game is
// in the underworld or overworld module, submodule 0.
func (e *Emu) ALTTPPlaying() {
	e.Do("frame 200")
	for i := 0; i < 60; i++ {
		if m := e.Read(0x7E0010, 1)[0]; m == 0x07 || m == 0x09 || m == 0x0E {
			break
		}
		if i%2 == 0 {
			e.Do("input 1 start")
		} else {
			e.Do("input 1 a")
		}
		e.Do("frame 4")
		e.Do("input 1")
		e.Do("frame 20")
	}
	e.ALTTPWaitPlaying()
}

// ALTTPWaitPlaying runs frames until the game is in the underworld or overworld module at submodule 0, pressing A
// through dialogs.
func (e *Emu) ALTTPWaitPlaying() {
	for i := 0; i < 1000; i++ {
		b := e.Read(0x7E0010, 2)
		m, s := b[0], b[1]
		if (m == 0x07 || m == 0x09) && s == 0 {
			e.Do("input 1")
			e.Do("frame 30")
			if b2 := e.Read(0x7E0010, 2); b2[0] == m && b2[1] == 0 {
				return
			}
			continue
		}
		if m == 0x0E && i%2 == 0 {
			e.Do("input 1 a")
		} else {
			e.Do("input 1")
		}
		e.Do("frame 6")
	}
	e.t.Fatalf("never got in a game")
}
