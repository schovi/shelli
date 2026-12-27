package daemon

import (
	"encoding/base64"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/schovi/shelli/internal/vterm"
)

const (
	readModeFrom    = "from"
	readModeAdvance = "advance"
	promptTailBytes = 8 * 1024
)

func readPosition(meta *SessionMeta, cursor string) int64 {
	if cursor != "" {
		return meta.Cursors[cursor]
	}
	return meta.ReadPos
}

func (s *Server) setReadPosition(req Request, meta *SessionMeta, position int64) error {
	if readPosition(meta, req.Cursor) == position {
		return nil
	}
	return s.storage.UpdateMeta(req.Name, func(meta *SessionMeta) {
		if req.Cursor == "" {
			meta.ReadPos = position
			return
		}
		if meta.Cursors == nil {
			meta.Cursors = make(map[string]int64)
		}
		meta.Cursors[req.Cursor] = position
	})
}

func (s *Server) outputPosition(h *sessionHandle) (int64, error) {
	if h.screen != nil {
		return int64(h.screen.Version()), nil // #nosec G115 -- version counter won't reach int64 max
	}
	return s.storage.Size(h.name)
}

func (s *Server) handleWaitRead(req Request, h *sessionHandle, state SessionState, exitCode *int) Response {
	if req.StartPosition < 0 {
		return Response{Success: false, Error: "start position must be non-negative"}
	}
	if req.WaitPrompt && h.tuiMode {
		return Response{Success: false, Error: "prompt waits are not supported for TUI sessions"}
	}

	position, err := s.outputPosition(h)
	if err != nil {
		return Response{Success: false, Error: fmt.Sprintf("get size: %v", err)}
	}
	if req.Mode == readModeAdvance {
		if req.StartPosition > position {
			return Response{Success: true}
		}
		meta, err := s.storage.LoadMeta(h.name)
		if err != nil {
			return Response{Error: fmt.Sprintf("load meta: %v", err)}
		}
		if req.StartPosition > readPosition(meta, req.Cursor) {
			if err := s.setReadPosition(req, meta, req.StartPosition); err != nil {
				return Response{Error: fmt.Sprintf("advance read position: %v", err)}
			}
		}
		return Response{Success: true}
	}

	start := req.StartPosition
	if start > position {
		start = 0
	}
	data := map[string]any{"position": position, "start_position": start, "state": state, "output": ""}
	if exitCode != nil {
		data["exit_code"] = *exitCode
	}

	if position == start {
		return Response{Success: true, Data: data}
	}

	switch {
	case h.screen != nil:
		data["output"] = h.screen.Render()
	default:
		output, err := s.storage.ReadFrom(h.name, start)
		if err != nil {
			return Response{Success: false, Error: fmt.Sprintf("read output: %v", err)}
		}
		data["output"] = string(output)
		if !utf8.Valid(output) {
			data["output_base64"] = base64.StdEncoding.EncodeToString(output)
		}
		if req.WaitPrompt {
			tail := output[max(0, len(output)-promptTailBytes):]
			tailStart := max(0, position-promptTailBytes)
			if start > tailStart {
				tail, err = s.storage.ReadFrom(h.name, tailStart)
				if err != nil {
					return Response{Success: false, Error: fmt.Sprintf("read prompt: %v", err)}
				}
			}
			meta, err := s.storage.LoadMeta(h.name)
			if err != nil {
				return Response{Success: false, Error: fmt.Sprintf("load meta: %v", err)}
			}
			line := vterm.CursorLine(string(tail), meta.Cols)
			data["prompt"] = looksLikePrompt(line, h.promptBeforeInput)
			data["changed_at"] = h.outputChangedAt.Format(time.RFC3339Nano)
		}
	}

	return Response{Success: true, Data: data}
}

func looksLikePrompt(line, previous string) bool {
	if strings.TrimSpace(line) == "" {
		return false
	}
	if line == previous {
		return true
	}

	trimmed := strings.TrimRight(line, " ")
	if trimmed == line {
		return false
	}
	last, _ := utf8.DecodeLastRuneInString(trimmed)
	return strings.ContainsRune("$%#>):❯➜λ»✗", last)
}
