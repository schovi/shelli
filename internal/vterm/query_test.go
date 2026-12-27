package vterm

import (
	"strings"
	"testing"
)

func TestQueryResponderReply(t *testing.T) {
	tests := []struct {
		name   string
		chunks []string
		want   string
	}{
		{name: "plain output", chunks: []string{"hello\r\n\x1b[31mred\x1b[0m"}},
		{name: "primary attributes", chunks: []string{"\x1b[c"}, want: "\x1b[?62;22c"},
		{name: "fish startup", chunks: []string{"\x1b[?u\x1b[>0q\x1b]11;?\x1b\\\x1b[?1049h\x1b[?1049l\x1b[0c"}, want: "\x1b[?62;22c"},
		{name: "secondary attributes", chunks: []string{"\x1b[>c"}, want: "\x1b[>1;10;0c"},
		{name: "status", chunks: []string{"\x1b[5n"}, want: "\x1b[0n"},
		{name: "cursor position", chunks: []string{"one\ntwo\x1b[6n"}, want: "\x1b[2;4R"},
		{name: "query split between chunks", chunks: []string{"ab\x1b[", "6", "n"}, want: "\x1b[1;3R"},
		{name: "answered once", chunks: []string{"\x1b[c", "\r\n", "$ "}, want: "\x1b[?62;22c"},
		{name: "several queries in order", chunks: []string{"\x1b[5n>\x1b[6n"}, want: "\x1b[0n\x1b[1;2R"},
		{name: "position after long output", chunks: []string{strings.Repeat("line\r\n", 5000), ">> \x1b[6n"}, want: "\x1b[24;4R"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			responder := NewQueryResponder(80, 24)
			var got string
			for _, chunk := range test.chunks {
				got += string(responder.Reply([]byte(chunk)))
			}
			if got != test.want {
				t.Errorf("Reply = %q, want %q", got, test.want)
			}
		})
	}
}

func TestQueryResponderKeepsBoundedHistory(t *testing.T) {
	responder := NewQueryResponder(80, 24)
	for range 100 {
		responder.Reply(make([]byte, 4096))
	}
	if len(responder.history) > queryHistoryBytes {
		t.Errorf("history = %d bytes, want at most %d", len(responder.history), queryHistoryBytes)
	}
}
