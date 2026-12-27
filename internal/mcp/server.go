package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

const ProtocolVersion = "2025-11-25"

const (
	maxPendingCalls = 64
	drainTimeout    = 2 * time.Second
)

type Server struct {
	tools   *ToolRegistry
	version string
	reader  *bufio.Reader
	writer  io.Writer
	mu      sync.Mutex
}

func NewServer(tools *ToolRegistry, version string) *Server {
	return &Server{
		tools:   tools,
		version: version,
		reader:  bufio.NewReader(os.Stdin),
		writer:  os.Stdout,
	}
}

type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  interface{}     `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

type Error struct {
	Code    int         `json:"code"`
	Message string      `json:"message"`
	Data    interface{} `json:"data,omitempty"`
}

type InitializeParams struct {
	ProtocolVersion string         `json:"protocolVersion"`
	Capabilities    map[string]any `json:"capabilities"`
	ClientInfo      struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"clientInfo"`
}

type InitializeResult struct {
	ProtocolVersion string         `json:"protocolVersion"`
	Capabilities    map[string]any `json:"capabilities"`
	ServerInfo      struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"serverInfo"`
	Instructions string `json:"instructions"`
}

type ToolsListResult struct {
	Tools []ToolDef `json:"tools"`
}

type ToolDef struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	InputSchema map[string]interface{} `json:"inputSchema"`
	Annotations map[string]bool        `json:"annotations,omitempty"`
}

type CallToolParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type CallToolResult struct {
	Content []ContentBlock `json:"content"`
	IsError bool           `json:"isError,omitempty"`

	// delivered runs after the response went out, so a cancelled or lost call does not consume output.
	delivered func()
}

type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type pendingCall struct {
	done   chan struct{}
	cancel context.CancelFunc
}

type toolCalls struct {
	pending       map[string]*pendingCall
	lastBySession map[string]*pendingCall
	running       sync.WaitGroup
}

func (calls *toolCalls) remove(key, session string, call *pendingCall) {
	delete(calls.pending, key)
	if calls.lastBySession[session] == call {
		delete(calls.lastBySession, session)
	}
}

// Match string IDs by value while preserving numeric IDs without a float conversion.
func requestKey(id json.RawMessage) string {
	if len(id) > 0 && id[0] == '"' {
		var value string
		_ = json.Unmarshal(id, &value)
		return "string:" + value
	}
	return string(id)
}

func (s *Server) Run() error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := toolCalls{
		pending:       make(map[string]*pendingCall),
		lastBySession: make(map[string]*pendingCall),
	}

	for {
		line, err := s.reader.ReadBytes('\n')
		if len(line) > 0 {
			s.handleLine(ctx, line, &calls)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read: %w", err)
		}
	}

	drained := make(chan struct{})
	go func() {
		calls.running.Wait()
		close(drained)
	}()
	timer := time.NewTimer(drainTimeout)
	defer timer.Stop()
	select {
	case <-drained:
	case <-timer.C:
	}
	return nil
}

func (s *Server) handleLine(ctx context.Context, line []byte, calls *toolCalls) {
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		if len(req.ID) == 0 && bytes.HasPrefix(bytes.TrimSpace(line), []byte("{")) && json.Valid(line) {
			return
		}
		s.sendError(json.RawMessage("null"), -32700, "Parse error", err.Error())
		return
	}
	if len(req.ID) == 0 {
		if req.Method == "notifications/cancelled" {
			var params struct {
				RequestID json.RawMessage `json:"requestId"`
			}
			if json.Unmarshal(req.Params, &params) == nil {
				s.mu.Lock()
				if call := calls.pending[requestKey(params.RequestID)]; call != nil {
					call.cancel()
				}
				s.mu.Unlock()
			}
		}
		return
	}

	switch req.Method {
	case "initialize":
		s.handleInitialize(&req)
	case "tools/list":
		s.handleToolsList(&req)
	case "tools/call":
		s.scheduleToolCall(ctx, &req, calls)
	case "ping":
		s.sendResult(req.ID, map[string]string{})
	default:
		s.sendError(req.ID, -32601, "Method not found", req.Method)
	}
}

func (s *Server) scheduleToolCall(ctx context.Context, req *Request, calls *toolCalls) {
	var params CallToolParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		s.sendError(req.ID, -32602, "Invalid params", err.Error())
		return
	}
	handler := s.tools.handler(params.Name)
	if handler == nil {
		s.sendError(req.ID, -32602, "Unknown tool", params.Name)
		return
	}

	var session struct {
		Name string `json:"name"`
	}
	if params.Name != "list" {
		_ = json.Unmarshal(params.Arguments, &session)
	}

	key := requestKey(req.ID)
	s.mu.Lock()
	if len(calls.pending) >= maxPendingCalls || calls.pending[key] != nil {
		s.mu.Unlock()
		s.sendError(req.ID, -32000, "Too many pending calls or duplicate request ID", "")
		return
	}

	callContext, cancel := context.WithCancel(ctx)
	call := &pendingCall{done: make(chan struct{}), cancel: cancel}
	calls.pending[key] = call
	previous := calls.lastBySession[session.Name]
	if session.Name != "" {
		calls.lastBySession[session.Name] = call
	}
	calls.running.Add(1)
	s.mu.Unlock()

	go func() {
		defer calls.running.Done()
		defer close(call.done)
		defer cancel()
		if previous != nil {
			select {
			case <-previous.done:
			case <-ctx.Done():
				return
			}
		}

		var result *CallToolResult
		err := callContext.Err()
		if err == nil {
			result, err = s.tools.call(callContext, handler, params.Arguments)
		}
		if err != nil {
			result = &CallToolResult{
				Content: []ContentBlock{{Type: "text", Text: err.Error()}},
				IsError: true,
			}
		}

		s.mu.Lock()
		calls.remove(key, session.Name, call)
		if callContext.Err() != nil {
			s.mu.Unlock()
			return
		}
		err = s.writeResponse(Response{JSONRPC: "2.0", ID: req.ID, Result: result})
		s.mu.Unlock()
		// Other sessions must not wait for the daemon here. The next call for this session waits for call.done.
		if err == nil && result.delivered != nil {
			result.delivered()
		}
	}()
}

func (s *Server) handleInitialize(req *Request) {
	var params InitializeParams
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			s.sendError(req.ID, -32602, "Invalid params", err.Error())
			return
		}
	}
	result := InitializeResult{
		ProtocolVersion: ProtocolVersion,
		Capabilities: map[string]any{
			"tools": map[string]any{},
		},
	}
	switch params.ProtocolVersion {
	case "2024-11-05", "2025-06-18", ProtocolVersion:
		result.ProtocolVersion = params.ProtocolVersion
	}
	result.ServerInfo.Name = "shelli"
	result.ServerInfo.Version = s.version
	result.Instructions = instructions

	s.sendResult(req.ID, result)
}

func (s *Server) handleToolsList(req *Request) {
	tools := s.tools.List()
	s.sendResult(req.ID, ToolsListResult{Tools: tools})
}

func (s *Server) sendResult(id json.RawMessage, result interface{}) {
	s.send(Response{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
	})
}

func (s *Server) sendError(id json.RawMessage, code int, message, data string) {
	s.send(Response{
		JSONRPC: "2.0",
		ID:      id,
		Error: &Error{
			Code:    code,
			Message: message,
			Data:    data,
		},
	})
}

func (s *Server) send(resp Response) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.writeResponse(resp)
}

func (s *Server) writeResponse(resp Response) error {
	return json.NewEncoder(s.writer).Encode(resp)
}
