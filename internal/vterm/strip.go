package vterm

import (
	"image"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/vt"
)

const replayViewportRows = 24

var ansiPatterns = []*regexp.Regexp{
	regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z~]`),            // CSI sequences (colors, cursor, etc)
	regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`), // OSC sequences
	regexp.MustCompile(`\x1b[()][AB012]`),                   // Character set selection
	regexp.MustCompile(`\x1b[=>]`),                          // Keypad modes
	regexp.MustCompile(`\x1b\[\?[0-9;]*[hlsr]`),             // DEC private modes
	regexp.MustCompile(`\x1b[A-Za-z]`),                      // Simple ESC+letter sequences
	regexp.MustCompile(`\r`),                                // Carriage returns
}

var cursorAnyPattern = regexp.MustCompile(`\x1b\[\d*;?\d*[HFfGdABCD]`)

// loneNewline matches \n not preceded by \r (standalone line feeds).
var loneNewline = regexp.MustCompile(`(?:^|[^\r])\n`)

// overwritePattern matches text that goes back in its line, such as a progress bar.
var overwritePattern = regexp.MustCompile(`\x08|\r[^\r\n]`)

var lineToken = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|(?s:.)`)

// overwriteLines keeps the text that a terminal shows after backspaces, carriage returns and line erases.
func overwriteLines(s string) string {
	var result strings.Builder
	var line []string
	column := 0
	for _, token := range lineToken.FindAllString(s, -1) {
		switch {
		case token == "\n":
			result.WriteString(strings.Join(line, ""))
			result.WriteByte('\n')
			line, column = line[:0], 0
		case token == "\r":
			column = 0
		case token == "\b":
			column = max(0, column-1)
		case token == "\x1b[K" || token == "\x1b[0K":
			line = line[:min(column, len(line))]
		case token == "\x1b[2K":
			for i := range line {
				line[i] = " "
			}
		case len(token) > 1 && token[0] == '\x1b':
		default:
			for len(line) <= column {
				line = append(line, " ")
			}
			line[column] = token
			column++
		}
	}
	result.WriteString(strings.Join(line, ""))
	return result.String()
}

// Strip removes ANSI escape sequences from s. When cursor positioning sequences
// are detected, a temporary VT emulator is used for correct rendering. Otherwise,
// a fast regex-based strip is used.
func Strip(s string, cols int) string {
	if s == "" {
		return ""
	}
	if cols <= 0 {
		cols = 200
	}

	if !cursorAnyPattern.MatchString(s) {
		result := s
		if overwritePattern.MatchString(s) {
			result = overwriteLines(s)
		}
		for _, re := range ansiPatterns {
			result = re.ReplaceAllString(result, "")
		}
		return result
	}

	rows := strings.Count(s, "\n") + 100
	if rows > 256 {
		// shortcut: large replays use terminal-sized cursor coordinates, revisit for larger redraws.
		rows = replayViewportRows
	}
	emu, closeEmulator := newReplayEmulator(cols, rows)
	defer closeEmulator()

	var history strings.Builder
	var alternate bool
	var pendingScroll bool
	var scrollRow string
	emu.SetCallbacks(vt.Callbacks{
		AltScreen: func(active bool) {
			alternate = active
			pendingScroll = false
		},
		CursorPosition: func(old, next image.Point) {
			if alternate {
				return
			}

			// x/vt moves the cursor to the top before scrolling, then restores it.
			if pendingScroll && old.Y == 0 && next.Y == rows-1 && old.X == next.X {
				history.WriteString(scrollRow)
				history.WriteByte('\n')
				pendingScroll = false
				return
			}

			pendingScroll = old.Y == rows-1 && next.Y == 0 && old.X == next.X
			if pendingScroll {
				// Wait for the restore before keeping this row.
				scrollRow = strings.TrimRight(replayRow(emu, 0, cols), " ")
			}
		},
	})

	input := normalizeNewlines(s)
	start := 0
	// Separate escape sequences so two cursor commands cannot mimic a scroll.
	// Split only before control bytes to keep UTF-8 graphemes intact.
	for index, character := range input {
		rawC1 := character == utf8.RuneError && input[index] >= 0x80 && input[index] <= 0x9f
		if index > start && (character == '\x1b' || rawC1) {
			emu.WriteString(input[start:index])
			pendingScroll = false
			start = index
		}
	}
	emu.WriteString(input[start:])

	result := strings.ReplaceAll(emu.String(), "\r\n", "\n")
	result = strings.ReplaceAll(result, "\r", "")
	history.WriteString(result)
	return trimTrailingEmptyLines(history.String())
}

// CursorLine returns the plain text before the cursor on its current row.
func CursorLine(s string, cols int) string {
	if s == "" {
		return ""
	}
	if cols <= 0 {
		cols = 80
	}
	emu, closeEmulator := newReplayEmulator(cols, replayViewportRows)
	defer closeEmulator()

	// A byte tail can start with UTF-8 continuation bytes that resemble C1 controls.
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	emu.WriteString(normalizeNewlines(s))
	cursor := emu.CursorPosition()
	return replayRow(emu, cursor.Y, cursor.X)
}

func replayRow(emu *vt.Emulator, row, end int) string {
	var text strings.Builder
	for column := 0; column < end; {
		cell := emu.CellAt(column, row)
		if cell == nil || cell.Width == 0 {
			text.WriteByte(' ')
			column++
			continue
		}
		text.WriteString(cell.Content)
		column += cell.Width
	}
	return text.String()
}

func newReplayEmulator(cols, rows int) (*vt.Emulator, func()) {
	emu := vt.NewEmulator(cols, rows)
	// Terminal queries block until a reader drains the response pipe.
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		io.Copy(io.Discard, emu) //nolint:errcheck
	}()
	return emu, func() {
		if pipe, ok := emu.InputPipe().(io.Closer); ok {
			pipe.Close()
		}
		<-drainDone
		emu.Close()
	}
}

// StripDefault strips ANSI with a default column width of 200.
func StripDefault(s string) string {
	return Strip(s, 200)
}

// normalizeNewlines converts standalone \n (not preceded by \r) to \r\n,
// matching what a real terminal driver does with ONLCR.
func normalizeNewlines(s string) string {
	// Fast path: no standalone \n
	if !loneNewline.MatchString(s) {
		return s
	}

	var b strings.Builder
	b.Grow(len(s) + 32)
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' && (i == 0 || s[i-1] != '\r') {
			b.WriteByte('\r')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
