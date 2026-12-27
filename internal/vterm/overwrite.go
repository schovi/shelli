package vterm

import (
	"regexp"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

const tabWidth = 8

// overwritePattern matches text that goes back in its line, such as a progress bar.
var overwritePattern = regexp.MustCompile(`\x08|\r[^\r\n]|\x1b\[[0-2]?K|\x1b\[0?J`)

var lineToken = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[ -/]+[0-~]|\x1b[0-~]|(?s:.)`)

// overwriteLines keeps the text that a terminal shows after backspaces, carriage returns and line erases.
func overwriteLines(s string) string {
	var result strings.Builder
	for s != "" {
		line, rest, found := strings.Cut(s, "\n")
		line = strings.TrimRight(line, "\r")
		if overwritePattern.MatchString(line) {
			line = overwriteLine(line)
		}
		result.WriteString(line)
		if found {
			result.WriteByte('\n')
		}
		s = rest
	}
	return result.String()
}

func overwriteLine(line string) string {
	var row terminalRow
	column := 0
	for _, token := range lineToken.FindAllString(line, -1) {
		switch token {
		case "\r":
			column = 0
			continue
		case "\b":
			column = max(0, column-1)
			continue
		case "\t":
			// A tab moves the cursor over existing text and keeps it.
			column += tabWidth - column%tabWidth
			continue
		case "\x1b[K", "\x1b[0K", "\x1b[J", "\x1b[0J":
			row.eraseRight(column)
			continue
		case "\x1b[1K":
			row.eraseLeft(column)
			continue
		case "\x1b[2K":
			row.start, row.cells = column, row.cells[:0]
			continue
		}
		if token[0] < ' ' {
			continue
		}

		width := ansi.StringWidth(token)
		if row.join(column, token, width) {
			continue
		}
		row.put(column, token, width)
		column += width
	}
	return row.String()
}

// terminalRow holds one cell per column from start. An empty cell continues the wide cell before it.
type terminalRow struct {
	start int
	cells []string
}

// join adds combining characters, and the parts of a joined emoji, to the character before the column.
func (row *terminalRow) join(column int, token string, width int) bool {
	const maxCellBytes = 64
	index := row.head(column - 1)
	joined := index >= 0 && strings.HasSuffix(row.cells[index], "\u200d")
	if width > 0 && !joined {
		return false
	}
	if index >= 0 && len(row.cells[index]) < maxCellBytes {
		row.cells[index] += token
	}
	return true
}

func (row *terminalRow) head(column int) int {
	index := column - row.start
	if index < 0 || index >= len(row.cells) {
		return -1
	}
	for index > 0 && row.cells[index] == "" {
		index--
	}
	return index
}

// split turns a wide cell into spaces before a part of it changes.
func (row *terminalRow) split(column int) {
	index := row.head(column)
	if index < 0 {
		return
	}
	for next := index + 1; next < len(row.cells) && row.cells[next] == ""; next++ {
		row.cells[index], row.cells[next] = " ", " "
	}
}

func (row *terminalRow) put(column int, token string, width int) {
	if column < row.start {
		padding := make([]string, row.start-column, row.start-column+len(row.cells))
		for i := range padding {
			padding[i] = " "
		}
		row.start, row.cells = column, append(padding, row.cells...)
	}
	index := column - row.start
	for len(row.cells) < index+width {
		row.cells = append(row.cells, " ")
	}
	for i := range width {
		row.split(column + i)
		row.cells[index+i] = ""
	}
	row.cells[index] = token
}

func (row *terminalRow) eraseRight(column int) {
	if column <= row.start {
		row.start, row.cells = column, row.cells[:0]
		return
	}
	row.split(column)
	row.cells = row.cells[:min(column-row.start, len(row.cells))]
}

func (row *terminalRow) eraseLeft(column int) {
	end := column + 1
	if end <= row.start {
		return
	}
	row.split(column)
	row.cells = row.cells[min(end-row.start, len(row.cells)):]
	row.start = end
}

func (row *terminalRow) String() string {
	if len(row.cells) == 0 {
		return ""
	}
	return strings.Repeat(" ", row.start) + strings.Join(row.cells, "")
}
