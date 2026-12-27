package vterm

import (
	"fmt"
	"regexp"
	"strings"
)

const (
	queryHistoryBytes = 8 * 1024
	longestQueryBytes = 8
)

var terminalQuery = regexp.MustCompile(`\x1b\[(?:0?c|>0?c|5n|6n)`)

// QueryResponder answers the terminal queries that programs block on at startup
// in sessions that have no live screen. It is not safe for concurrent use.
type QueryResponder struct {
	cols, rows int
	history    []byte
	scrolled   bool
}

func NewQueryResponder(cols, rows int) *QueryResponder {
	return &QueryResponder{cols: cols, rows: rows}
}

func (r *QueryResponder) Resize(cols, rows int) {
	r.cols, r.rows = cols, rows
}

// Reply takes the next chunk of program output and returns the bytes to write
// back to the program, or nil when the chunk completes no query.
func (r *QueryResponder) Reply(output []byte) []byte {
	seen := len(r.history)
	r.history = append(r.history, output...)

	var reply []byte
	// A query can be split between two chunks.
	scanStart := max(0, seen-longestQueryBytes)
	for _, match := range terminalQuery.FindAllIndex(r.history[scanStart:], -1) {
		start, end := scanStart+match[0], scanStart+match[1]
		if end <= seen {
			continue
		}
		switch query := r.history[start:end]; {
		case query[len(query)-1] == 'c' && query[2] == '>':
			reply = append(reply, "\x1b[>1;10;0c"...)
		case query[len(query)-1] == 'c':
			reply = append(reply, "\x1b[?62;22c"...)
		case query[2] == '5':
			reply = append(reply, "\x1b[0n"...)
		default:
			reply = append(reply, r.cursorReport(r.history[:start])...)
		}
	}

	if excess := len(r.history) - queryHistoryBytes; excess > 0 {
		r.history = append(r.history[:0], r.history[excess:]...)
		r.scrolled = true
	}
	return reply
}

func (r *QueryResponder) cursorReport(output []byte) string {
	emu, closeEmulator := newReplayEmulator(r.cols, r.rows)
	defer closeEmulator()
	if r.scrolled {
		// The cursor of a session with dropped history is at the bottom.
		fmt.Fprintf(emu, "\x1b[%d;1H", r.rows)
	}
	emu.WriteString(normalizeNewlines(strings.ToValidUTF8(string(output), "")))
	cursor := emu.CursorPosition()
	return fmt.Sprintf("\x1b[%d;%dR", cursor.Y+1, cursor.X+1)
}
