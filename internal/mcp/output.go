package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/schovi/shelli/internal/daemon"
	"github.com/schovi/shelli/internal/vterm"
	"github.com/schovi/shelli/internal/wait"
)

const defaultMaxOutputBytes = 50000
const maxSearchMatches = 200

func truncateOutput(output string, limit int) (string, bool) {
	if len(output) <= limit {
		return output, false
	}

	const notice = "[... %d bytes omitted. Use read with search, head, tail, or a larger max_output_bytes ...]"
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

func textResult(text string) *CallToolResult {
	return &CallToolResult{Content: []ContentBlock{{Type: "text", Text: text}}}
}

func (r *CallToolResult) addExitCode(code int) {
	r.Content = append(r.Content, ContentBlock{Type: "text", Text: fmt.Sprintf("[the program ended with exit code %d]", code)})
}

func jsonResult(value any) *CallToolResult {
	data, _ := json.Marshal(value)
	return textResult(string(data))
}

func outputResult(output string, limit int, stripAnsi bool, note error) *CallToolResult {
	if stripAnsi {
		output = vterm.TrimPadding(vterm.StripDefault(output))
	}
	output, _ = truncateOutput(output, limit)
	if output == "" {
		output = "[no new output]"
	}
	result := textResult(output)
	if note != nil {
		// A separate block keeps shelli's words apart from the program's output.
		text := fmt.Sprintf("[%v. The program may still run or wait for input. Use read with settle_ms or wait_pattern to get more.]", note)
		if errors.Is(note, wait.ErrSessionExited) {
			text = fmt.Sprintf("[%v]", note)
		}
		result.Content = append(result.Content, ContentBlock{Type: "text", Text: text})
	}
	return result
}

// formatMatches uses the grep layout: "12:" marks a match and "11-" marks context.
func formatMatches(response *daemon.SearchResponse) string {
	var text strings.Builder
	matches := response.Matches[:min(len(response.Matches), maxSearchMatches)]
	last := 0
	for index, match := range matches {
		first := match.LineNumber - len(match.Before)
		if last > 0 && first > last+1 {
			text.WriteString("--\n")
		}
		for i, line := range match.Before {
			if first+i > last {
				fmt.Fprintf(&text, "%d-%s\n", first+i, strings.TrimRight(line, "\r"))
			}
		}
		fmt.Fprintf(&text, "%d:%s\n", match.LineNumber, strings.TrimRight(match.Line, "\r"))
		last = match.LineNumber
		for i, line := range match.After {
			if index+1 < len(matches) && match.LineNumber+i+1 >= matches[index+1].LineNumber {
				break
			}
			fmt.Fprintf(&text, "%d-%s\n", match.LineNumber+i+1, strings.TrimRight(line, "\r"))
			last = match.LineNumber + i + 1
		}
	}
	fmt.Fprintf(&text, "[%d matches", response.TotalMatches)
	if response.TotalMatches > len(matches) {
		fmt.Fprintf(&text, ", first %d shown", len(matches))
	}
	text.WriteString("]")
	return text.String()
}
