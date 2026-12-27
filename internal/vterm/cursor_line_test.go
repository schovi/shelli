package vterm

import (
	"strings"
	"testing"
)

func TestCursorLine(t *testing.T) {
	tests := []struct {
		name, input, want string
		cols              int
	}{
		{name: "Python prompt", input: "previous\n" + replayPrompt, want: ">>> "},
		{name: "shell prompt", input: "user@host:~$ ", want: "user@host:~$ "},
		{name: "autosuggestion", input: "$ echo\x1b[90m hello\x1b[0m\x1b[6D", want: "$ echo"},
		{name: "empty"},
		{name: "zsh prompt spacing", input: "%" + strings.Repeat(" ", 19) + "\r% \x1b[K", want: "% ", cols: 20},
		{name: "partial rune", input: "\x9ddiscard\n>>> ", want: ">>> "},
		{name: "partial escape", input: "31mold output\n>>> \x1b[", want: ">>> "},
		{name: "wide grapheme", input: "👩‍💻 > \x1b[c", want: "👩‍💻 > "},
		{name: "default width", input: strings.Repeat("x", 80) + "> ", want: "> ", cols: -1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := CursorLine(test.input, test.cols); got != test.want {
				t.Errorf("CursorLine = %q, want %q", got, test.want)
			}
		})
	}
}
