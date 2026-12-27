package wait

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxEscapeBytes  = 32
	maxPromptLength = 64

	outputStartMark = "\x1b]133;C"  // Shell integration: the output of the command starts here.
	editorEndMark   = "\x1b[?2004l" // A line editor turns bracketed paste off when Enter ends the line.
)

var (
	escapePrefix = regexp.MustCompile(`^\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[ -/]*[0-Z\\^-~])`)

	cursorLeft = regexp.MustCompile(`^\x1b\[(\d*)D$`)

	// Titles and marks after the echo can repeat the command.
	leadingMarks    = regexp.MustCompile(`^(?:[\r\n]|\x1b\[[0-?]*[ -/]*[@-~])*(?:\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)(?:[\r\n]|\x1b\[[0-?]*[ -/]*[@-~])*)*\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	unfinishedMarks = regexp.MustCompile(`^(?:[\r\n]|\x1b\[[0-?]*[ -/]*[@-~])*\x1b\][^\x07\x1b]*\x1b?$`)
)

// afterEcho returns the output after the echo of a typed line, or "" while the echo still arrives.
// Without an echo it returns all output.
// shortcut: it follows only the first line of multi-line input, extend it when patterns match later lines too early.
func afterEcho(output, input string) string {
	input, _, _ = strings.Cut(strings.TrimLeft(input, "\r\n"), "\n")
	input, _, _ = strings.Cut(input, "\r")
	want := visible([]rune(input))
	if len(want) == 0 {
		return output
	}

	if mark := strings.Index(output, outputStartMark); mark >= 0 {
		return afterMarks(output[mark:])
	}
	if end, traced := traceEcho(output, want); traced {
		line, _, ended := strings.Cut(output[end:], "\n")
		if !strings.ContainsAny(strings.TrimSuffix(line, "\r"), "\x1b\r\b") && len(visible([]rune(line))) > 0 {
			// Plain text after the input means that the program printed it and not the terminal.
			return output
		}
		if !ended {
			return ""
		}
		return afterMarks(output[end+len(line):])
	}

	// Line editors redraw long lines in ways that the trace cannot follow.
	edited, rest, found := strings.Cut(output, editorEndMark)
	edited = escapeSequence.ReplaceAllString(edited, "")
	if !found || !strings.Contains(string(visible([]rune(edited))), string(want[:min(4, len(want))])) {
		return output
	}
	if strings.HasSuffix(strings.TrimRight(edited, "\r"), "\n") {
		return afterMarks(rest)
	}
	lineEnd := strings.IndexByte(rest, '\n')
	if lineEnd < 0 {
		return ""
	}
	return afterMarks(rest[lineEnd:])
}

func afterMarks(output string) string {
	output = output[len(leadingMarks.FindString(output)):]
	if unfinishedMarks.MatchString(output) {
		return ""
	}
	return "\r\n" + strings.TrimLeft(output, "\r\n")
}

// traceEcho finds the end of the wanted characters at the start of the output. An echo that has not fully arrived ends at the end of the output.
func traceEcho(output string, want []rune) (int, bool) {
	var shown []rune
	count := 0
	returned := false
	promptLimit := 0
	for i := 0; i < len(output); {
		if output[i] == '\x1b' {
			sequence := escapePrefix.FindString(output[i:])
			if sequence == "" {
				return len(output), len(output)-i < maxEscapeBytes
			}
			i += len(sequence)
			if columns := cursorLeft.FindStringSubmatch(sequence); columns != nil {
				distance, _ := strconv.Atoi(columns[1])
				shown = shown[:max(0, len(shown)-max(1, distance))]
				count = len(visible(shown))
			}
			if sequence == "\x1b[0J" || sequence == "\x1b[J" {
				// Node prints its prompt and the whole line again.
				shown, count, promptLimit = nil, 0, maxPromptLength
			}
			continue
		}
		character, size := utf8.DecodeRuneInString(output[i:])
		i += size
		last := len(shown) - 1
		switch {
		case character == '\r':
			returned = true
			continue
		case character == '\b':
			if last >= 0 {
				if !unicode.IsSpace(shown[last]) {
					count--
				}
				shown = shown[:last]
			}
		case character == '\n':
			return 0, false
		case character == ' ':
			shown = append(shown, character)
		case unicode.IsControl(character):
		case returned && last >= 0 && shown[last] == character:
			// zsh prints the first character of a wrapped row twice.
		default:
			shown = append(shown, character)
			count++
		}
		returned = false
		if count >= len(want) {
			if text := visible(shown); slices.Equal(text[len(text)-len(want):], want) {
				return i, true
			}
			if count >= len(want)+promptLimit {
				return 0, false
			}
		}
	}
	return len(output), promptLimit > 0 || slices.Equal(visible(shown), want[:min(count, len(want))])
}

func visible(text []rune) []rune {
	return slices.DeleteFunc(slices.Clone(text), func(character rune) bool {
		return unicode.IsSpace(character) || unicode.IsControl(character)
	})
}
