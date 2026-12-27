package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/schovi/shelli/internal/daemon"
	"github.com/schovi/shelli/internal/vterm"
)

const defaultMaxOutputBytes = 50000
const maxSearchMatches = 200

var maxOutputBytesSchema = map[string]interface{}{
	"type":        "integer",
	"minimum":     1,
	"default":     defaultMaxOutputBytes,
	"description": "Maximum output text bytes, measured before JSON escaping. If the limit is smaller than the omission notice, the notice still appears.",
}

func parseOutputLimit(value json.RawMessage) (int, error) {
	if len(value) == 0 {
		return defaultMaxOutputBytes, nil
	}
	var limit int
	if err := json.Unmarshal(value, &limit); err != nil || limit <= 0 {
		return 0, fmt.Errorf("max_output_bytes must be a positive integer")
	}
	return limit, nil
}

func truncateOutput(output string, limit int) (string, bool) {
	if len(output) <= limit {
		return output, false
	}

	const notice = "[... %d bytes omitted. Use search, or read with head/tail or a larger max_output_bytes ...]"
	budget := max(0, limit-len(fmt.Sprintf(notice, len(output)))-2)
	head := budget / 5
	tail := len(output) - (budget - head)

	for head > 0 && !utf8.RuneStart(output[head]) {
		head--
	}
	for tail < len(output) && !utf8.RuneStart(output[tail]) {
		tail++
	}
	if lineEnd := strings.LastIndexByte(output[:head+1], '\n'); lineEnd > 0 {
		head = lineEnd
	}
	if tail < len(output) && output[tail-1] != '\n' {
		if lineEnd := strings.IndexByte(output[tail:], '\n'); lineEnd >= 0 && tail+lineEnd+1 < len(output) {
			tail += lineEnd + 1
		}
	}

	text := fmt.Sprintf(notice, tail-head)
	if head > 0 {
		text = output[:head] + "\n" + text
	}
	if tail < len(output) {
		text += "\n" + output[tail:]
	}
	return text, true
}

func outputResult(fields map[string]interface{}, output string, position, limit int, stripAnsi bool, warning error) *CallToolResult {
	if stripAnsi {
		output = vterm.StripDefault(output)
	}
	output, truncated := truncateOutput(output, limit)
	fields["output"] = output
	fields["position"] = position
	if truncated {
		fields["truncated"] = true
	}
	if warning != nil {
		fields["warning"] = warning.Error()
	}
	data, _ := json.MarshalIndent(fields, "", "  ")
	return &CallToolResult{
		Content: []ContentBlock{{Type: "text", Text: string(data)}},
		IsError: warning != nil,
	}
}

func searchResult(response *daemon.SearchResponse) *CallToolResult {
	result := struct {
		daemon.SearchResponse
		Truncated bool `json:"truncated,omitempty"`
	}{SearchResponse: *response}
	if len(result.Matches) > maxSearchMatches {
		result.Matches = result.Matches[:maxSearchMatches]
		result.Truncated = true
	}
	data, _ := json.MarshalIndent(result, "", "  ")
	return &CallToolResult{Content: []ContentBlock{{Type: "text", Text: string(data)}}}
}
