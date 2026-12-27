package vterm

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const replayPrompt = "\x1b[?2004h\x1b[?1h\x1b=\x1b[?25l\x1b[1;35m>>> \x1b[0m\x1b[?12l\x1b[?25h"

func numberedOutput(count int) string {
	var output strings.Builder
	for line := 1; line <= count; line++ {
		fmt.Fprintln(&output, line)
	}
	return output.String()
}

func TestStripLargeOutput(t *testing.T) {
	output := numberedOutput(200000)
	input := "\x1b[1G" + replayPrompt + "\n" + output + "\x1b[1G" + replayPrompt
	start := time.Now()
	got := Strip(input, 80)
	t.Logf("200000 lines took %s", time.Since(start))
	if time.Since(start) > 45*time.Second {
		t.Error("Strip exceeded 45 seconds")
	}
	assertOutput(t, got, ">>>\n"+output+">>>")
}

func TestStripScrollRedraw(t *testing.T) {
	output := numberedOutput(5100)
	input := "\x1b[1G" + output + "first\nsecond\n\x1b[2A\x1b[2K\x1b[31m👩‍💻\x1b[0m\n\x1b[2Kdone"
	assertOutput(t, Strip(input, 80), output+"👩‍💻\ndone")
}

func TestStripScrollAndClear(t *testing.T) {
	output := numberedOutput(5100)
	input := "\x1b[1G" + output + "\x1b[?1049h" + strings.Repeat("alternate\n", 200) +
		"\x1b[?1049l\x1b[H\x1b[2Jdone"
	assertOutput(t, Strip(input, 80), numberedOutput(5100-replayViewportRows+1)+"done")
}

func assertOutput(t *testing.T, got, want string) {
	t.Helper()
	gotLines, wantLines := strings.Split(got, "\n"), strings.Split(want, "\n")
	if len(gotLines) != len(wantLines) {
		t.Fatalf("got %d lines, want %d", len(gotLines), len(wantLines))
	}
	for index, line := range wantLines {
		if gotLines[index] != line {
			t.Fatalf("line %d = %q, want %q", index+1, gotLines[index], line)
		}
	}
}

func TestStripCursorJumpsDoNotScroll(t *testing.T) {
	output := numberedOutput(200)
	input := "\x1b[1G" + output + "\x1b[H\x1b[9999H"
	assertOutput(t, Strip(input, 80), strings.TrimSuffix(output, "\n"))
}

func TestStripWrappedRows(t *testing.T) {
	input := "\x1b[1G" + strings.Repeat("x", 100*4) + "\x1b[31m👩‍💻yz\x1b[0m"
	want := strings.Repeat("xxxx\n", 100) + "👩‍💻yz"
	assertOutput(t, Strip(input, 4), want)
}
