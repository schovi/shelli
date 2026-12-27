package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/schovi/shelli/internal/daemon"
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

func TestOutputResultStripsBeforeMeasuring(t *testing.T) {
	result := outputResult(map[string]interface{}{}, "\x1b[31mhello\x1b[0m", 15, 5, true, nil)
	var fields map[string]interface{}
	if err := json.Unmarshal([]byte(result.Content[0].Text), &fields); err != nil {
		t.Fatal(err)
	}
	if fields["output"] != "hello" || fields["position"] != float64(15) || fields["truncated"] != nil {
		t.Fatalf("unexpected result: %v", fields)
	}
}

func TestSearchResultLimit(t *testing.T) {
	for _, total := range []int{200, 201} {
		response := daemon.SearchResponse{Matches: make([]daemon.SearchMatch, total), TotalMatches: total}
		result := searchResult(&response)
		var got struct {
			daemon.SearchResponse
			Truncated *bool
		}
		if err := json.Unmarshal([]byte(result.Content[0].Text), &got); err != nil {
			t.Fatal(err)
		}
		if got.TotalMatches != total || len(got.Matches) != 200 {
			t.Fatalf("unexpected count: %d of %d", len(got.Matches), got.TotalMatches)
		}
		if (total == 200 && got.Truncated != nil) || (total > 200 && (got.Truncated == nil || !*got.Truncated)) {
			t.Fatalf("unexpected truncated field for %d matches", total)
		}
	}
}
