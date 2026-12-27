package mcp

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/schovi/shelli/internal/daemon"
	"github.com/schovi/shelli/internal/wait"
)

func TestOutputTruncation(t *testing.T) {
	for name, output := range map[string]string{
		"single line": "start " + strings.Repeat("界", 20000) + " end",
		"many lines":  strings.Repeat("line with a quote and a backslash: \" \\\n", 2000),
	} {
		t.Run(name, func(t *testing.T) {
			for _, limit := range []int{1, 150, defaultMaxOutputBytes} {
				got, truncated := truncateOutput(output, limit)
				if !truncated || !utf8.ValidString(got) || (limit > 1 && len(got) > limit) {
					t.Fatalf("limit %d: invalid output of %d bytes", limit, len(got))
				}
				prefix, rest, found := strings.Cut(got, "[... ")
				if !found {
					t.Fatal("omission notice missing")
				}
				notice, suffix, _ := strings.Cut(rest, "\n")
				prefix = strings.TrimSuffix(prefix, "\n")
				var omitted int
				if _, err := fmt.Sscanf(notice, "%d bytes omitted.", &omitted); err != nil {
					t.Fatal(err)
				}
				if omitted != len(output)-len(prefix)-len(suffix) {
					t.Errorf("limit %d: incorrect omitted byte count: %d", limit, omitted)
				}
				if !strings.HasPrefix(output, prefix) || !strings.HasSuffix(output, suffix) {
					t.Errorf("limit %d: output does not retain the original start and end", limit)
				}
			}
		})
	}
}

func TestOutputResult(t *testing.T) {
	colored := "\x1b[31mhello\x1b[0m"
	if got := outputResult(colored, 5, true, nil); len(got.Content) != 1 || got.Content[0].Text != "hello" {
		t.Errorf("strips before it measures: %+v", got.Content)
	}
	if got := outputResult(colored, 100, false, nil).Content[0].Text; got != colored {
		t.Errorf("raw output: %q", got)
	}
	got := outputResult("partial", 100, true, wait.ErrNoPrompt)
	if got.IsError || len(got.Content) != 2 || got.Content[0].Text != "partial" || !strings.Contains(got.Content[1].Text, "no prompt") {
		t.Errorf("note: %+v", got)
	}
}

func TestFormatMatches(t *testing.T) {
	response := &daemon.SearchResponse{TotalMatches: 3, Matches: []daemon.SearchMatch{
		{LineNumber: 2, Line: "hit a\r", Before: []string{"one"}, After: []string{"hit b"}},
		{LineNumber: 3, Line: "hit b", Before: []string{"hit a\r"}, After: []string{"four"}},
		{LineNumber: 9, Line: "hit c", Before: []string{"eight"}, After: []string{}},
	}}
	want := "1-one\n2:hit a\n3:hit b\n4-four\n--\n8-eight\n9:hit c\n[3 matches]"
	if got := formatMatches(response); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}

	many := &daemon.SearchResponse{TotalMatches: 201, Matches: make([]daemon.SearchMatch, 201)}
	for i := range many.Matches {
		many.Matches[i].LineNumber = i + 1
	}
	got := formatMatches(many)
	if strings.Contains(got, "201:") || !strings.HasSuffix(got, "[201 matches, first 200 shown]") {
		t.Errorf("limit: %s", got[len(got)-60:])
	}
}
