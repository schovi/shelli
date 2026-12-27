package vterm

import (
	"math/rand"
	"strings"
	"testing"
	"time"
)

func TestOverwriteLineMatchesTerminal(t *testing.T) {
	random := rand.New(rand.NewSource(1)) // #nosec G404 -- a fixed seed keeps the test repeatable
	tokens := []string{
		"a", "Z", "é", "界", "x", " ", "\t", "\b", "\b\b", "\r", "\r",
		"\x1b[K", "\x1b[0K", "\x1b[1K", "\x1b[2K", "\x1b[31m", "\x1b[0m", "\x1b(B",
	}
	for range 3000 {
		var input strings.Builder
		for range 1 + random.Intn(12) {
			input.WriteString(tokens[random.Intn(len(tokens))])
		}
		emu, closeEmulator := newReplayEmulator(200, 2)
		emu.WriteString(input.String())
		want := strings.TrimRight(replayRow(emu, 0, 200), " ")
		closeEmulator()
		got := strings.TrimRight(overwriteLine(input.String()), " ")
		if got != want {
			t.Fatalf("%q: got %q, terminal shows %q", input.String(), got, want)
		}
	}
}

func TestOverwriteLinesIsLinear(t *testing.T) {
	const count = 50000
	for name, input := range map[string]string{
		"erase line":  strings.Repeat("x", count) + strings.Repeat("\r\x1b[2K", count),
		"erase typed": strings.Repeat("x", count) + strings.Repeat("\x1b[2Ky", count),
		"erase left":  strings.Repeat("x", count) + strings.Repeat("\b\x1b[1K", count),
		"progress":    strings.Repeat("\r 50% done", count),
		"lines":       strings.Repeat("a\bb\n", count),
	} {
		start := time.Now()
		StripDefault(input)
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Errorf("%s took %s", name, elapsed)
		} else {
			t.Logf("%s took %s", name, elapsed)
		}
	}
}
