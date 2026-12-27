package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/schovi/shelli/internal/vterm"
)

type SessionInfo struct {
	Name      string `json:"name"`
	PID       int    `json:"pid"`
	Command   string `json:"command"`
	CreatedAt string `json:"created_at"`
	State     string `json:"state"`
	StoppedAt string `json:"stopped_at,omitempty"`
	ExitCode  *int   `json:"exit_code,omitempty"`
}

type sessionHandle struct {
	name      string
	pid       int
	command   string
	state     SessionState
	createdAt time.Time
	stoppedAt *time.Time

	pty             *ptyHandle
	process         *os.Process
	terminating     bool
	terminationDone chan struct{}
	terminatedAt    time.Time
	finished        chan struct{}
	exitCode        *int
	screen          *vterm.Screen
	responder       *vterm.QueryResponder
	tuiMode         bool

	outputMu          sync.Mutex
	deleted           bool
	outputError       string
	lastInputPosition int64
	promptBeforeInput string
	outputChangedAt   time.Time
}

type Server struct {
	mu      sync.Mutex
	handles map[string]*sessionHandle

	socketDir    string
	socketInfo   os.FileInfo
	storage      OutputStorage
	listener     net.Listener
	lock         *os.File
	fileStorage  bool
	dataDir      string
	shutdownOnce sync.Once
	shuttingDown bool
	sessions     sync.WaitGroup

	stoppedTTL      time.Duration
	cleanupStopChan chan struct{}
}

type ServerOption func(*Server)

func WithStorage(storage OutputStorage) ServerOption {
	return func(s *Server) {
		s.storage = storage
	}
}

func WithFileStorage(dataDir string) ServerOption {
	return func(s *Server) {
		s.fileStorage = true
		s.dataDir = dataDir
	}
}

func WithStoppedTTL(ttl time.Duration) ServerOption {
	return func(s *Server) {
		s.stoppedTTL = ttl
	}
}

func WithSocketDir(dir string) ServerOption {
	return func(s *Server) {
		s.socketDir = dir
	}
}

// Deprecated: use WithStorage instead
func WithMaxOutputSize(size int) ServerOption {
	return func(s *Server) {
		if mem, ok := s.storage.(*MemoryStorage); ok {
			mem.maxOutputSize = size
		}
	}
}

func RuntimeDir() (string, error) {
	return filepath.Join(os.TempDir(), fmt.Sprintf("shelli-%d", os.Getuid())), nil
}

func NewServer(opts ...ServerOption) (*Server, error) {
	runtimeDir, err := RuntimeDir()
	if err != nil {
		return nil, err
	}

	s := &Server{
		handles:         make(map[string]*sessionHandle),
		socketDir:       runtimeDir,
		storage:         NewMemoryStorage(DefaultMaxOutputSize),
		cleanupStopChan: make(chan struct{}),
	}

	for _, opt := range opts {
		opt(s)
	}

	return s, nil
}

func (s *Server) recoverSessions() error {
	sessions, err := s.storage.ListSessions()
	if err != nil {
		return err
	}

	for _, name := range sessions {
		if err := ValidateSessionName(name); err != nil {
			log.Printf("skip invalid session name %q: %v", name, err)
			continue
		}
		meta, err := s.storage.LoadMeta(name)
		if err != nil {
			log.Printf("recover metadata for session %q: %v", name, err)
			now := time.Now()
			meta = &SessionMeta{Name: name, State: StateStopped, CreatedAt: now, StoppedAt: &now, Cols: 80, Rows: 24}
			if err := s.storage.SaveMeta(name, meta); err != nil {
				return fmt.Errorf("save recovered session %q: %w", name, err)
			}
		} else if meta.State == StateRunning {
			meta.State = StateStopped
			now := time.Now()
			meta.StoppedAt = &now
			if err := s.storage.SaveMeta(name, meta); err != nil {
				return fmt.Errorf("save recovered session %q: %w", name, err)
			}
		}

		s.handles[name] = &sessionHandle{
			name:      name,
			pid:       meta.PID,
			command:   meta.Command,
			state:     meta.State,
			createdAt: meta.CreatedAt,
			stoppedAt: meta.StoppedAt,
			exitCode:  meta.ExitCode,
			tuiMode:   meta.TUIMode,
		}
	}

	return nil
}

func SocketPath() (string, error) {
	runtimeDir, err := RuntimeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(runtimeDir, "shelli.sock"), nil
}

func (s *Server) socketPath() string {
	return filepath.Join(s.socketDir, "shelli.sock")
}

func (s *Server) Start() error {
	s.mu.Lock()
	if s.shuttingDown {
		s.mu.Unlock()
		return nil
	}
	if s.listener != nil {
		s.mu.Unlock()
		return ErrDaemonRunning
	}
	listener, err := s.listen()
	if err != nil {
		s.mu.Unlock()
		return err
	}
	s.listener = listener
	if s.stoppedTTL > 0 {
		go s.runCleanup()
	}
	s.mu.Unlock()

	for {
		conn, err := listener.Accept()
		if err != nil {
			s.mu.Lock()
			isShutdown := s.listener == nil
			s.mu.Unlock()
			if isShutdown {
				return nil
			}
			return err
		}
		go s.handleConn(conn)
	}
}

func (s *Server) runCleanup() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-s.cleanupStopChan:
			return
		case <-ticker.C:
			s.cleanupExpiredSessions()
		}
	}
}

func (s *Server) cleanupExpiredSessions() {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	for name, h := range s.handles {
		if h.state == StateStopped && h.stoppedAt != nil {
			if now.Sub(*h.stoppedAt) > s.stoppedTTL {
				if err := s.deleteLocked(h); err != nil {
					log.Printf("delete expired session %q: %v", name, err)
				}
			}
		}
	}
}

func (s *Server) Shutdown() {
	s.shutdownOnce.Do(func() {
		s.mu.Lock()
		s.shuttingDown = true
		close(s.cleanupStopChan)
		if s.listener != nil {
			s.listener.Close()
			s.listener = nil
			path := s.socketPath()
			if info, err := ownedSocket(path); err == nil && os.SameFile(info, s.socketInfo) {
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					log.Printf("remove daemon socket: %v", err)
				}
			}
		}
		for _, h := range s.handles {
			s.terminateLocked(h)
		}
		s.mu.Unlock()

		s.sessions.Wait()
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.lock != nil {
			s.lock.Close()
		}
	})
}

type Request struct {
	Version     int      `json:"version,omitempty"`
	Action      string   `json:"action"`
	Name        string   `json:"name,omitempty"`
	Command     string   `json:"command,omitempty"`
	Input       string   `json:"input,omitempty"`
	InputBytes  []byte   `json:"input_bytes,omitempty"`
	Newline     bool     `json:"newline,omitempty"`
	Mode        string   `json:"mode,omitempty"`
	HeadLines   int      `json:"head_lines,omitempty"`
	TailLines   int      `json:"tail_lines,omitempty"`
	Cursor      string   `json:"cursor,omitempty"`
	Pattern     string   `json:"pattern,omitempty"`
	Before      int      `json:"before,omitempty"`
	After       int      `json:"after,omitempty"`
	IgnoreCase  bool     `json:"ignore_case,omitempty"`
	StripANSI   bool     `json:"strip_ansi,omitempty"`
	Cols        int      `json:"cols,omitempty"`
	Rows        int      `json:"rows,omitempty"`
	Env         []string `json:"env,omitempty"`
	CallerEnv   bool     `json:"caller_env,omitempty"`
	Cwd         string   `json:"cwd,omitempty"`
	TUIMode     bool     `json:"tui_mode,omitempty"`
	Snapshot    bool     `json:"snapshot,omitempty"`
	SettleMs    int      `json:"settle_ms,omitempty"`
	TimeoutSec  int      `json:"timeout_sec,omitempty"`
	IfNotExists bool     `json:"if_not_exists,omitempty"`

	StartPosition int64 `json:"start_position,omitempty"`
	WaitPrompt    bool  `json:"wait_prompt,omitempty"`
}

type Response struct {
	Success bool        `json:"success"`
	Error   string      `json:"error,omitempty"`
	Data    interface{} `json:"data,omitempty"`
}

func (s *Server) handleConn(conn net.Conn) {
	defer conn.Close()
	defer func() {
		if r := recover(); r != nil {
			log.Printf("PANIC in handleConn: %v\n%s", r, debug.Stack())
		}
	}()

	var req Request
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		s.sendResponse(conn, Response{Success: false, Error: err.Error()})
		return
	}

	if req.Version != ProtocolVersion && req.Version != 0 {
		s.sendResponse(conn, Response{
			Success: false,
			Error:   fmt.Sprintf("protocol version mismatch: client=%d, daemon=%d. Stop the running daemon with SIGTERM (kill -TERM <daemon-pid>), then run shelli daemon with the matching binary", req.Version, ProtocolVersion),
		})
		return
	}

	var resp Response
	switch req.Action {
	case "create":
		resp = s.handleCreate(req)
	case "list":
		resp = s.handleList()
	case "read":
		resp = s.handleRead(req)
	case "send":
		resp = s.handleSend(req)
	case "stop":
		resp = s.handleStop(req)
	case "kill":
		resp = s.handleKill(req)
	case "search":
		resp = s.handleSearch(req)
	case "info":
		resp = s.handleInfo(req)
	case "clear":
		resp = s.handleClear(req)
	case "resize":
		resp = s.handleResize(req)
	case "size":
		resp = s.handleSize(req)
	case "ping":
		resp = Response{Success: true, Data: "pong"}
	default:
		resp = Response{Success: false, Error: "unknown action"}
	}

	s.sendResponse(conn, resp)
}

func (s *Server) sendResponse(conn net.Conn, resp Response) {
	json.NewEncoder(conn).Encode(resp)
}

func (s *Server) handleCreate(req Request) Response {
	if err := ValidateSessionName(req.Name); err != nil {
		return Response{Success: false, Error: err.Error()}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.shuttingDown {
		return Response{Error: "daemon is shutting down"}
	}

	if h, exists := s.handles[req.Name]; exists {
		if req.IfNotExists && h.state == StateRunning {
			return Response{Success: true, Data: map[string]interface{}{
				"name":    h.name,
				"pid":     h.pid,
				"command": h.command,
				"existed": true,
			}}
		}
		return Response{Success: false, Error: fmt.Sprintf("session %q already exists", req.Name)}
	}

	cmd, command, err := sessionCommand(req)
	if err != nil {
		return Response{Error: err.Error()}
	}

	cols := req.Cols
	if cols <= 0 {
		cols = 80
	}
	rows := req.Rows
	if rows <= 0 {
		rows = 24
	}

	terminal, err := startPTY(cmd, cols, rows)
	if err != nil {
		return Response{Success: false, Error: fmt.Sprintf("start pty: %v", err)}
	}

	now := time.Now()
	meta := &SessionMeta{
		Name:      req.Name,
		Command:   command,
		PID:       cmd.Process.Pid,
		State:     StateRunning,
		CreatedAt: now,
		ReadPos:   0,
		Cols:      cols,
		Rows:      rows,
		TUIMode:   req.TUIMode,
	}

	if err := s.storage.Create(req.Name, meta); err != nil {
		abortProcess(cmd)
		terminal.file.Close()
		return Response{Success: false, Error: fmt.Sprintf("create storage: %v", err)}
	}

	h := &sessionHandle{
		name:            req.Name,
		pid:             cmd.Process.Pid,
		command:         command,
		state:           StateRunning,
		createdAt:       now,
		pty:             terminal,
		process:         cmd.Process,
		finished:        make(chan struct{}),
		terminationDone: make(chan struct{}),
		tuiMode:         req.TUIMode,
	}
	if req.TUIMode {
		h.screen = vterm.New(cols, rows)
	} else {
		h.responder = vterm.NewQueryResponder(cols, rows)
	}

	s.handles[req.Name] = h

	s.sessions.Add(1)
	go s.captureOutput(h)

	return Response{Success: true, Data: map[string]interface{}{
		"name":       h.name,
		"pid":        h.pid,
		"command":    h.command,
		"created_at": h.createdAt,
		"cols":       cols,
		"rows":       rows,
	}}
}

func (s *Server) captureOutput(h *sessionHandle) {
	defer s.sessions.Done()
	defer close(h.finished)
	defer func() {
		if r := recover(); r != nil {
			log.Printf("PANIC in captureOutput[%s]: %v\n%s", h.name, r, debug.Stack())
		}
	}()

	exitCode := s.drainAndReap(h)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.handles[h.name] != h {
		return
	}
	h.exitCode = exitCode
	h.state = StateStopped
	now := time.Now()
	h.stoppedAt = &now
	if err := s.storage.UpdateMeta(h.name, func(meta *SessionMeta) {
		meta.State = StateStopped
		meta.StoppedAt = &now
		meta.ExitCode = h.exitCode
	}); err != nil {
		log.Printf("save exit metadata for session %q: %v", h.name, err)
	}
}

func (s *Server) drainAndReap(h *sessionHandle) *int {
	replies := make(terminalReplies, 16)
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for reply := range replies {
			_, _ = h.pty.Write(reply)
		}
	}()
	defer func() {
		_ = h.pty.file.Close()
		close(replies)
		<-writerDone
	}()

	if h.screen != nil {
		readerDone := make(chan struct{})
		go func() {
			defer close(readerDone)
			h.screen.ReadResponses(replies)
		}()
		defer func() {
			_ = h.screen.Close()
			<-readerDone
		}()
	}

	buf := make([]byte, ReadBufferSize)
	const drainPeriod = 100 * time.Millisecond
	var drainUntil time.Time
	for {
		if drainUntil.IsZero() {
			select {
			case <-h.terminationDone:
				drainUntil = h.terminatedAt.Add(drainPeriod)
			default:
			}
		}
		deadline := drainUntil
		if deadline.IsZero() {
			deadline = time.Now().Add(drainPeriod)
		}
		_ = h.pty.file.SetReadDeadline(deadline)
		count, readErr := h.pty.file.Read(buf)
		if count > 0 {
			data := buf[:count]
			h.outputMu.Lock()
			if !h.deleted {
				if h.screen != nil {
					h.screen.Write(data)
				} else {
					if err := s.storage.Append(h.name, data); err != nil && h.outputError != err.Error() {
						h.outputError = err.Error()
						log.Printf("append output for session %q: %v", h.name, err)
					}
					if reply := h.responder.Reply(data); len(reply) > 0 {
						replies.Write(reply)
					}
				}
				h.outputChangedAt = time.Now()
			}
			h.outputMu.Unlock()
		}
		// macOS revokes the PTY at leader exit even if descendants keep the slave open.
		if readErr != nil && !errors.Is(readErr, os.ErrDeadlineExceeded) {
			break
		}
		if !drainUntil.IsZero() && !time.Now().Before(drainUntil) {
			break
		}
	}

	// Closing the master while the leader still runs can send it a hangup.
	for {
		if code, reaped := s.reap(h); reaped {
			return code
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (s *Server) handleList() Response {
	s.mu.Lock()
	defer s.mu.Unlock()

	result := make([]SessionInfo, 0, len(s.handles))
	for _, h := range s.handles {
		info := SessionInfo{
			Name:      h.name,
			PID:       h.pid,
			Command:   h.command,
			CreatedAt: h.createdAt.Format(time.RFC3339),
			State:     string(h.state),
			ExitCode:  h.exitCode,
		}
		if h.stoppedAt != nil {
			info.StoppedAt = h.stoppedAt.Format(time.RFC3339)
		}
		result = append(result, info)
	}

	sort.Slice(result, func(i, j int) bool {
		return result[i].CreatedAt < result[j].CreatedAt
	})

	return Response{Success: true, Data: result}
}

func (s *Server) handleRead(req Request) Response {
	if req.Snapshot {
		return s.handleSnapshot(req)
	}

	s.mu.Lock()
	h, exists := s.handles[req.Name]
	if !exists {
		s.mu.Unlock()
		return Response{Success: false, Error: fmt.Sprintf("session %q not found", req.Name)}
	}
	sessState := h.state
	exitCode := h.exitCode
	screen := h.screen
	storage := s.storage
	s.mu.Unlock()

	h.outputMu.Lock()
	defer h.outputMu.Unlock()
	if h.deleted {
		return Response{Error: fmt.Sprintf("session %q was killed", h.name)}
	}

	if req.Mode == readModeFrom || req.Mode == readModeAdvance {
		return s.handleWaitRead(req, h, sessState, exitCode)
	}
	if screen != nil {
		return s.handleReadTUI(req, screen, sessState)
	}

	meta, err := storage.LoadMeta(req.Name)
	if err != nil {
		return Response{Success: false, Error: fmt.Sprintf("load meta: %v", err)}
	}

	mode := req.Mode
	if mode == "" {
		mode = ReadModeNew
	}

	var result string
	var totalLen int64

	switch mode {
	case ReadModeNew:
		totalLen, err = storage.Size(req.Name)
		if err != nil {
			return Response{Success: false, Error: fmt.Sprintf("get size: %v", err)}
		}

		readPos := readPosition(meta, req.Cursor)

		if readPos >= totalLen {
			result = ""
		} else {
			output, err := storage.ReadFrom(req.Name, readPos)
			if err != nil {
				return Response{Success: false, Error: fmt.Sprintf("read output: %v", err)}
			}
			result = string(output)
		}

		if err := s.setReadPosition(req, meta, totalLen); err != nil {
			return Response{Error: fmt.Sprintf("save read position: %v", err)}
		}
	default:
		output, err := storage.ReadAll(req.Name)
		if err != nil {
			return Response{Success: false, Error: fmt.Sprintf("read output: %v", err)}
		}
		result = string(output)
		totalLen, err = storage.Size(req.Name)
		if err != nil {
			return Response{Success: false, Error: fmt.Sprintf("get size: %v", err)}
		}
	}

	if req.HeadLines > 0 || req.TailLines > 0 {
		result = LimitLines(result, req.HeadLines, req.TailLines)
	}

	return Response{Success: true, Data: map[string]interface{}{
		"output":   result,
		"position": totalLen,
		"state":    sessState,
	}}
}

func (s *Server) handleReadTUI(req Request, screen *vterm.Screen, state SessionState) Response {
	meta, err := s.storage.LoadMeta(req.Name)
	if err != nil {
		return Response{Success: false, Error: fmt.Sprintf("load meta: %v", err)}
	}

	mode := req.Mode
	if mode == "" {
		mode = ReadModeNew
	}

	var result string
	currentVersion := int64(screen.Version()) // #nosec G115 -- version counter won't reach int64 max

	switch mode {
	case ReadModeNew:
		readPos := readPosition(meta, req.Cursor)

		if readPos >= currentVersion {
			result = ""
		} else {
			result = screen.Render()
		}

		if err := s.setReadPosition(req, meta, currentVersion); err != nil {
			return Response{Error: fmt.Sprintf("save read position: %v", err)}
		}
	default:
		result = screen.Render()
	}

	if req.HeadLines > 0 || req.TailLines > 0 {
		result = LimitLines(result, req.HeadLines, req.TailLines)
	}

	return Response{Success: true, Data: map[string]interface{}{
		"output":   result,
		"position": currentVersion,
		"state":    state,
	}}
}

func LimitLines(output string, head, tail int) string {
	if output == "" {
		return ""
	}

	lines := strings.Split(output, "\n")

	if head > 0 {
		if head >= len(lines) {
			return output
		}
		return strings.Join(lines[:head], "\n")
	}

	if tail > 0 {
		if tail >= len(lines) {
			return output
		}
		return strings.Join(lines[len(lines)-tail:], "\n")
	}

	return output
}

func (s *Server) handleSnapshot(req Request) Response {
	s.mu.Lock()
	h, exists := s.handles[req.Name]
	if !exists {
		s.mu.Unlock()
		return Response{Success: false, Error: fmt.Sprintf("session %q not found", req.Name)}
	}
	if h.state != StateRunning {
		s.mu.Unlock()
		return Response{Success: false, Error: fmt.Sprintf("session %q is not running (snapshot requires a running TUI session)", req.Name)}
	}
	if h.screen == nil {
		s.mu.Unlock()
		return Response{Success: false, Error: fmt.Sprintf("session %q is not in TUI mode (snapshot requires --tui)", req.Name)}
	}
	if h.pty == nil {
		s.mu.Unlock()
		return Response{Success: false, Error: fmt.Sprintf("session %q PTY not available", req.Name)}
	}
	terminal := h.pty
	screen := h.screen
	meta, err := s.storage.LoadMeta(req.Name)
	s.mu.Unlock()
	if err != nil {
		return Response{Success: false, Error: fmt.Sprintf("load meta: %v", err)}
	}

	if screen.Version() == 0 {
		coldDeadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(coldDeadline) {
			time.Sleep(SnapshotPollInterval)
			if screen.Version() > 0 {
				break
			}
		}
	}

	tempCols := clampUint16(meta.Cols + 1)
	tempRows := clampUint16(meta.Rows + 1)
	if err := terminal.resize(int(tempCols), int(tempRows)); err != nil {
		return Response{Success: false, Error: fmt.Sprintf("temporary resize for snapshot: %v", err)}
	}
	screen.Resize(int(tempCols), int(tempRows))
	s.signalResize(h)
	time.Sleep(SnapshotResizePause)

	if err := terminal.resize(meta.Cols, meta.Rows); err != nil {
		return Response{Success: false, Error: fmt.Sprintf("resize for snapshot: %v", err)}
	}
	screen.Resize(meta.Cols, meta.Rows)
	s.signalResize(h)

	settleMs := req.SettleMs
	if settleMs <= 0 {
		settleMs = DefaultSnapshotSettleMs
	}
	settleDuration := time.Duration(settleMs) * time.Millisecond

	timeoutSec := req.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 10
	}
	maxTimeout := ClientDeadline - 5*time.Second
	timeout := time.Duration(timeoutSec) * time.Second
	if timeout > maxTimeout {
		timeout = maxTimeout
	}
	deadline := time.Now().Add(timeout)

	lastVersion := screen.Version()
	lastChangeTime := time.Now()
	for time.Now().Before(deadline) {
		time.Sleep(SnapshotPollInterval)
		v := screen.Version()
		if v != lastVersion {
			lastVersion = v
			lastChangeTime = time.Now()
			continue
		}
		if v > 0 && time.Since(lastChangeTime) >= settleDuration {
			break
		}
	}

	result := screen.String()

	if len(result) == 0 && time.Now().Before(deadline) {
		s.signalResize(h)
		lastVersion = screen.Version()
		lastChangeTime = time.Now()
		retrySettle := settleDuration * 2
		for time.Now().Before(deadline) {
			time.Sleep(SnapshotPollInterval)
			v := screen.Version()
			if v != lastVersion {
				lastVersion = v
				lastChangeTime = time.Now()
				continue
			}
			if v > 0 && time.Since(lastChangeTime) >= retrySettle {
				break
			}
		}
		result = screen.String()
	}

	if req.HeadLines > 0 || req.TailLines > 0 {
		result = LimitLines(result, req.HeadLines, req.TailLines)
	}

	s.mu.Lock()
	state := h.state
	s.mu.Unlock()
	return Response{Success: true, Data: map[string]interface{}{
		"output":   result,
		"position": int64(screen.Version()), // #nosec G115 -- version counter won't reach int64 max
		"state":    state,
	}}
}

func (s *Server) handleSend(req Request) Response {
	s.mu.Lock()
	h, ok := s.handles[req.Name]
	if !ok {
		s.mu.Unlock()
		return Response{Success: false, Error: fmt.Sprintf("session %q not found", req.Name)}
	}
	if h.state != StateRunning {
		s.mu.Unlock()
		return Response{Success: false, Error: fmt.Sprintf("session %q is stopped", req.Name)}
	}
	p := h.pty
	screen := h.screen
	s.mu.Unlock()

	if p == nil {
		return Response{Success: false, Error: fmt.Sprintf("session %q not running", req.Name)}
	}

	data := req.InputBytes
	if data == nil {
		data = []byte(req.Input)
	}
	enter := byte('\n')
	if screen != nil {
		// Full-screen apps read raw keys, and the Enter key sends a carriage return.
		enter = '\r'
		data = screen.EncodeKeys(data)
	}
	if req.Newline {
		data = append(data, enter)
	}

	var position int64
	count, err := p.write(data, func() error {
		h.outputMu.Lock()
		defer h.outputMu.Unlock()
		if h.deleted {
			return fmt.Errorf("session %q was killed", h.name)
		}
		var err error
		position, err = s.outputPosition(h)
		if err != nil {
			return err
		}
		h.lastInputPosition = position
		h.promptBeforeInput = ""
		if !h.tuiMode {
			cols, sizeErr := p.columns()
			if sizeErr == nil {
				tail, tailErr := s.storage.ReadFrom(h.name, max(0, position-promptTailBytes))
				if tailErr == nil {
					h.promptBeforeInput = vterm.CursorLine(string(tail), cols)
				}
			}
		}
		return nil
	})
	if err != nil {
		return Response{Error: fmt.Sprintf("delivered %d of %d bytes to the PTY: %v", count, len(data), err)}
	}
	return Response{Success: true, Data: map[string]any{"start_position": position, "binary_input": req.InputBytes != nil}}
}

func (s *Server) handleStop(req Request) Response {
	s.mu.Lock()
	h, exists := s.handles[req.Name]
	if !exists {
		s.mu.Unlock()
		return Response{Error: fmt.Sprintf("session %q not found", req.Name)}
	}
	if h.state == StateStopped {
		s.mu.Unlock()
		return Response{Success: true, Data: "already stopped"}
	}
	s.terminateLocked(h)
	s.mu.Unlock()
	<-h.finished
	return Response{Success: true}
}

func (s *Server) handleKill(req Request) Response {
	s.mu.Lock()
	h, exists := s.handles[req.Name]
	if !exists {
		s.mu.Unlock()
		return Response{Error: fmt.Sprintf("session %q not found", req.Name)}
	}
	s.terminateLocked(h)
	err := s.deleteLocked(h)
	s.mu.Unlock()
	if err != nil {
		return Response{Error: fmt.Sprintf("delete session: %v", err)}
	}
	if h.finished != nil {
		<-h.finished
	}
	return Response{Success: true}
}

func (s *Server) deleteLocked(h *sessionHandle) error {
	h.outputMu.Lock()
	defer h.outputMu.Unlock()
	if err := s.storage.Delete(h.name); err != nil {
		return err
	}
	h.deleted = true
	delete(s.handles, h.name)
	return nil
}

func (s *Server) handleSize(req Request) Response {
	s.mu.Lock()
	h, exists := s.handles[req.Name]
	if !exists {
		s.mu.Unlock()
		return Response{Success: false, Error: fmt.Sprintf("session %q not found", req.Name)}
	}
	state := h.state
	s.mu.Unlock()

	h.outputMu.Lock()
	defer h.outputMu.Unlock()

	size, err := s.outputPosition(h)
	if err != nil {
		return Response{Success: false, Error: fmt.Sprintf("get size: %v", err)}
	}
	data := map[string]any{
		"size":                size,
		"state":               state,
		"tui_mode":            h.tuiMode,
		"last_input_position": h.lastInputPosition,
	}
	if req.Mode == readModeFrom {
		meta, err := s.storage.LoadMeta(req.Name)
		if err != nil {
			return Response{Success: false, Error: fmt.Sprintf("load meta: %v", err)}
		}
		data["read_position"] = readPosition(meta, req.Cursor)
	}
	return Response{Success: true, Data: data}
}

func (s *Server) handleSearch(req Request) Response {
	if req.Before < 0 || req.After < 0 {
		return Response{Success: false, Error: "before and after must be non-negative"}
	}

	s.mu.Lock()
	h, exists := s.handles[req.Name]
	if !exists {
		s.mu.Unlock()
		return Response{Success: false, Error: fmt.Sprintf("session %q not found", req.Name)}
	}
	screen := h.screen
	storage := s.storage
	s.mu.Unlock()

	var output string
	if screen != nil {
		if req.StripANSI {
			output = screen.String()
		} else {
			output = screen.Render()
		}
	} else {
		outputBytes, err := storage.ReadAll(req.Name)
		if err != nil {
			return Response{Success: false, Error: fmt.Sprintf("read output: %v", err)}
		}
		output = string(outputBytes)
		if req.StripANSI {
			output = vterm.StripDefault(output)
		}
	}

	patternStr := req.Pattern
	if req.IgnoreCase {
		patternStr = "(?i)" + patternStr
	}

	re, err := regexp.Compile(patternStr)
	if err != nil {
		return Response{Success: false, Error: fmt.Sprintf("invalid pattern: %v", err)}
	}

	lines := strings.Split(output, "\n")
	var matches []map[string]interface{}

	for i, line := range lines {
		if re.MatchString(line) {
			beforeStart := max(0, i-req.Before)
			afterEnd := min(len(lines), i+req.After+1)

			beforeLines := make([]string, 0, i-beforeStart)
			for j := beforeStart; j < i; j++ {
				beforeLines = append(beforeLines, lines[j])
			}

			afterLines := make([]string, 0, afterEnd-i-1)
			for j := i + 1; j < afterEnd; j++ {
				afterLines = append(afterLines, lines[j])
			}

			matches = append(matches, map[string]interface{}{
				"line_number": i + 1,
				"line":        line,
				"before":      beforeLines,
				"after":       afterLines,
			})
		}
	}

	return Response{Success: true, Data: map[string]interface{}{
		"matches":       matches,
		"total_matches": len(matches),
	}}
}

func (s *Server) handleInfo(req Request) Response {
	s.mu.Lock()
	h, exists := s.handles[req.Name]
	if !exists {
		s.mu.Unlock()
		return Response{Success: false, Error: fmt.Sprintf("session %q not found", req.Name)}
	}
	defer s.mu.Unlock()
	h.outputMu.Lock()
	defer h.outputMu.Unlock()
	storage := s.storage

	meta, err := storage.LoadMeta(req.Name)
	if err != nil {
		return Response{Success: false, Error: fmt.Sprintf("load meta: %v", err)}
	}

	size, err := storage.Buffered(req.Name)
	if err != nil && h.outputError == "" {
		return Response{Success: false, Error: fmt.Sprintf("get size: %v", err)}
	}

	result := map[string]interface{}{
		"name":           h.name,
		"state":          string(h.state),
		"pid":            h.pid,
		"command":        h.command,
		"created_at":     h.createdAt.Format(time.RFC3339),
		"bytes_buffered": size,
		"read_position":  meta.ReadPos,
		"cols":           meta.Cols,
		"rows":           meta.Rows,
		"tui_mode":       meta.TUIMode,
	}

	if h.exitCode != nil {
		result["exit_code"] = *h.exitCode
	}
	if h.outputError != "" {
		result["output_error"] = h.outputError
	}

	if h.stoppedAt != nil {
		result["stopped_at"] = h.stoppedAt.Format(time.RFC3339)
	}

	if h.state == StateRunning {
		result["uptime_seconds"] = time.Since(h.createdAt).Seconds()
	}

	if len(meta.Cursors) > 0 {
		result["cursors"] = meta.Cursors
	}

	return Response{Success: true, Data: result}
}

func (s *Server) handleClear(req Request) Response {
	s.mu.Lock()
	h, exists := s.handles[req.Name]
	if !exists {
		s.mu.Unlock()
		return Response{Success: false, Error: fmt.Sprintf("session %q not found", req.Name)}
	}
	storage := s.storage
	s.mu.Unlock()

	h.outputMu.Lock()
	defer h.outputMu.Unlock()

	if h.deleted {
		return Response{Error: fmt.Sprintf("session %q was killed", h.name)}
	}
	if err := storage.Clear(req.Name); err != nil {
		return Response{Success: false, Error: fmt.Sprintf("clear: %v", err)}
	}

	h.lastInputPosition = 0
	h.promptBeforeInput = ""
	h.outputChangedAt = time.Time{}
	return Response{Success: true}
}

func (s *Server) handleResize(req Request) Response {
	if req.Cols <= 0 && req.Rows <= 0 {
		return Response{Success: false, Error: "at least one of cols or rows is required"}
	}

	s.mu.Lock()
	h, exists := s.handles[req.Name]
	if !exists {
		s.mu.Unlock()
		return Response{Success: false, Error: fmt.Sprintf("session %q not found", req.Name)}
	}

	if h.state != StateRunning {
		s.mu.Unlock()
		return Response{Success: false, Error: fmt.Sprintf("session %q is stopped", req.Name)}
	}

	defer s.mu.Unlock()
	h.outputMu.Lock()
	defer h.outputMu.Unlock()
	storage := s.storage

	meta, err := storage.LoadMeta(req.Name)
	if err != nil {
		return Response{Success: false, Error: fmt.Sprintf("load meta: %v", err)}
	}

	cols := req.Cols
	rows := req.Rows
	if cols <= 0 {
		cols = meta.Cols
	}
	if rows <= 0 {
		rows = meta.Rows
	}

	if err := h.pty.resize(cols, rows); err != nil {
		return Response{Error: fmt.Sprintf("resize: %v", err)}
	}
	if h.screen != nil {
		h.screen.Resize(cols, rows)
	} else {
		h.responder.Resize(cols, rows)
	}
	if h.process != nil {
		_ = h.process.Signal(syscall.SIGWINCH)
	}

	if err := storage.UpdateMeta(req.Name, func(m *SessionMeta) {
		m.Cols = cols
		m.Rows = rows
	}); err != nil {
		return Response{Success: false, Error: fmt.Sprintf("save meta: %v", err)}
	}

	return Response{Success: true, Data: map[string]interface{}{
		"cols": cols,
		"rows": rows,
	}}
}

func (s *Server) signalResize(h *sessionHandle) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h.process != nil {
		_ = h.process.Signal(syscall.SIGWINCH)
	}
}

func clampUint16(v int) uint16 {
	if v < 0 {
		return 0
	}
	if v > 65535 {
		return 65535
	}
	return uint16(v)
}
