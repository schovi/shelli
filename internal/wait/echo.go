package wait

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxEscapeBytes = 32

	outputStartMark = "\x1b]133;C"  // Shell integration: the output of the command starts here.
	editorEndMark   = "\x1b[?2004l" // A line editor turns bracketed paste off when Enter ends the line.
)

var (
	escapePrefix = regexp.MustCompile(`^\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[ -/]*[0-Z\\^-~])`)

	// Titles and marks after the echo can repeat the command.
	leadingMarks    = regexp.MustCompile(`^(?:[\r\n]|\x1b\[[0-?]*[ -/]*[@-~])*(?:\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)(?:[\r\n]|\x1b\[[0-?]*[ -/]*[@-~])*)*\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	unfinishedMarks = regexp.MustCompile(`^(?:[\r\n]|\x1b\[[0-?]*[ -/]*[@-~])*\x1b\][^\x07\x1b]*\x1b?$`)
)

// afterEcho returns the output after the echo of a typed line, or "" while the echo still arrives.
// Without an echo it returns all output.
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
	end, traced := traceEcho(output, want)
	if !traced {
		// Line editors redraw long lines in ways that the trace cannot follow.
		mark := strings.Index(output, editorEndMark)
		if mark < 0 || len(visible([]rune(escapeSequence.ReplaceAllString(output[:mark], "")))) == 0 {
			return output
		}
		end = mark
	}
	lineEnd := strings.IndexByte(output[end:], '\n')
	if lineEnd < 0 {
		return ""
	}
	return afterMarks(output[end+lineEnd:])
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
	for i := 0; i < len(output); {
		if output[i] == '\x1b' {
			sequence := escapePrefix.FindString(output[i:])
			if sequence == "" {
				return len(output), len(output)-i < maxEscapeBytes
			}
			i += len(sequence)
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
		if count == len(want) && slices.Equal(visible(shown), want) {
			return i, true
		}
		if count > len(want) {
			return 0, false
		}
	}
	return len(output), slices.Equal(visible(shown), want[:min(count, len(want))])
}

func visible(text []rune) []rune {
	return slices.DeleteFunc(slices.Clone(text), func(character rune) bool {
		return unicode.IsSpace(character) || unicode.IsControl(character)
	})
}
