package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
	"unicode/utf8"
)

type Client struct {
	customSocketPath string
}

func NewClient() *Client {
	return &Client{}
}

func NewClientWithSocketPath(path string) *Client {
	return &Client{customSocketPath: path}
}

func (c *Client) socketPath() (string, error) {
	if c.customSocketPath != "" {
		return c.customSocketPath, nil
	}
	return SocketPath()
}

func (c *Client) EnsureDaemon() error {
	socket, err := c.socketPath()
	if err != nil {
		return err
	}
	if err := runtimeDirectory(filepath.Dir(socket), true); err != nil {
		return err
	}
	if c.Ping() {
		return nil
	}

	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("get executable path: %w", err)
	}

	cmd := exec.Command(exePath, "daemon", "--auto-start") // #nosec G702 -- start the current executable
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start daemon: %w", err)
	}

	go cmd.Wait()

	deadline := time.Now().Add(DaemonStartTimeout)
	for time.Now().Before(deadline) {
		time.Sleep(DaemonPollInterval)
		if c.Ping() {
			return nil
		}
	}

	return fmt.Errorf("daemon failed to start within %s at %s. Run shelli daemon to see the startup error", DaemonStartTimeout, socket)
}

func (c *Client) Ping() bool {
	resp, err := c.send(Request{Action: "ping"})
	return err == nil && resp.Success
}

type CreateOptions struct {
	Command     string
	Env         []string
	Cwd         string
	Cols        int
	Rows        int
	TUIMode     bool
	IfNotExists bool
}

func (c *Client) Create(name string, opts CreateOptions) (map[string]interface{}, error) {
	if err := ValidateSessionName(name); err != nil {
		return nil, err
	}

	cwd, err := filepath.Abs(opts.Cwd)
	if err != nil {
		return nil, fmt.Errorf("resolve working directory: %w", err)
	}
	env := append(os.Environ(), "TERM=xterm-256color", "PWD="+cwd)
	env = append(env, opts.Env...)

	resp, err := c.send(Request{
		Action:      "create",
		Name:        name,
		Command:     opts.Command,
		Env:         env,
		CallerEnv:   true,
		Cwd:         cwd,
		Cols:        opts.Cols,
		Rows:        opts.Rows,
		TUIMode:     opts.TUIMode,
		IfNotExists: opts.IfNotExists,
	})
	if err != nil {
		return nil, err
	}
	if !resp.Success {
		return nil, fmt.Errorf("%s", resp.Error)
	}
	return extractMapData(resp)
}

func (c *Client) List() ([]SessionInfo, error) {
	resp, err := c.send(Request{Action: "list"})
	if err != nil {
		return nil, err
	}
	if !resp.Success {
		return nil, fmt.Errorf("%s", resp.Error)
	}

	data, err := json.Marshal(resp.Data)
	if err != nil {
		return nil, fmt.Errorf("marshal response: %w", err)
	}
	var sessions []SessionInfo
	if err := json.Unmarshal(data, &sessions); err != nil {
		return nil, fmt.Errorf("unmarshal sessions: %w", err)
	}
	return sessions, nil
}

func (c *Client) Read(name, mode string, headLines, tailLines int) (string, int, error) {
	resp, err := c.send(Request{
		Action:    "read",
		Name:      name,
		Mode:      mode,
		HeadLines: headLines,
		TailLines: tailLines,
	})
	if err != nil {
		return "", 0, err
	}
	if !resp.Success {
		return "", 0, fmt.Errorf("%s", resp.Error)
	}

	data, err := extractMapData(resp)
	if err != nil {
		return "", 0, err
	}

	output, ok := data["output"].(string)
	if !ok {
		return "", 0, fmt.Errorf("missing or invalid output field")
	}
	posFloat, ok := data["position"].(float64)
	if !ok {
		return "", 0, fmt.Errorf("missing or invalid position field")
	}
	return output, int(posFloat), nil
}

func (c *Client) Snapshot(name string, settleMs, timeoutSec, headLines, tailLines int) (string, int, error) {
	resp, err := c.send(Request{
		Action:     "read",
		Name:       name,
		Snapshot:   true,
		SettleMs:   settleMs,
		TimeoutSec: timeoutSec,
		HeadLines:  headLines,
		TailLines:  tailLines,
	})
	if err != nil {
		return "", 0, err
	}
	if !resp.Success {
		return "", 0, fmt.Errorf("%s", resp.Error)
	}

	data, err := extractMapData(resp)
	if err != nil {
		return "", 0, err
	}

	output, ok := data["output"].(string)
	if !ok {
		return "", 0, fmt.Errorf("missing or invalid output field")
	}
	posFloat, ok := data["position"].(float64)
	if !ok {
		return "", 0, fmt.Errorf("missing or invalid position field")
	}
	return output, int(posFloat), nil
}

func (c *Client) Send(name, input string, newline bool) error {
	_, err := c.sendInput(name, input, newline)
	return err
}

func (c *Client) sendInput(name, input string, newline bool) (*Response, error) {
	request := Request{Action: "send", Name: name, Input: input, Newline: newline}
	if !utf8.ValidString(input) {
		request.InputBytes = []byte(input)
		if newline {
			request.InputBytes = append(request.InputBytes, '\n')
		}
		request.Input = ""
		request.Newline = false
	}
	resp, err := c.send(request)
	if err != nil {
		return nil, err
	}
	if !resp.Success {
		return nil, fmt.Errorf("%s", resp.Error)
	}
	if request.InputBytes != nil {
		data, _ := resp.Data.(map[string]any)
		if data["binary_input"] != true {
			return nil, fmt.Errorf("running daemon does not support binary input")
		}
	}
	return resp, nil
}

func (c *Client) Stop(name string) error {
	resp, err := c.send(Request{
		Action: "stop",
		Name:   name,
	})
	if err != nil {
		return err
	}
	if !resp.Success {
		return fmt.Errorf("%s", resp.Error)
	}
	return nil
}

func (c *Client) Kill(name string) error {
	resp, err := c.send(Request{
		Action: "kill",
		Name:   name,
	})
	if err != nil {
		return err
	}
	if !resp.Success {
		return fmt.Errorf("%s", resp.Error)
	}
	return nil
}

type SearchRequest struct {
	Name       string
	Pattern    string
	Before     int
	After      int
	IgnoreCase bool
	StripANSI  bool
}

type SearchMatch struct {
	LineNumber int      `json:"line_number"`
	Line       string   `json:"line"`
	Before     []string `json:"before"`
	After      []string `json:"after"`
}

type SearchResponse struct {
	Matches      []SearchMatch `json:"matches"`
	TotalMatches int           `json:"total_matches"`
}

type InfoResponse struct {
	Name          string           `json:"name"`
	State         string           `json:"state"`
	PID           int              `json:"pid"`
	Command       string           `json:"command"`
	CreatedAt     string           `json:"created_at"`
	StoppedAt     string           `json:"stopped_at,omitempty"`
	ExitCode      *int             `json:"exit_code,omitempty"`
	OutputError   string           `json:"output_error,omitempty"`
	BytesBuffered int64            `json:"bytes_buffered"`
	ReadPosition  int64            `json:"read_position"`
	Cols          int              `json:"cols"`
	Rows          int              `json:"rows"`
	TUIMode       bool             `json:"tui_mode,omitempty"`
	Uptime        float64          `json:"uptime_seconds,omitempty"`
	Cursors       map[string]int64 `json:"cursors,omitempty"`
}

func (c *Client) Clear(name string) error {
	resp, err := c.send(Request{
		Action: "clear",
		Name:   name,
	})
	if err != nil {
		return err
	}
	if !resp.Success {
		return fmt.Errorf("%s", resp.Error)
	}
	return nil
}

func (c *Client) Resize(name string, cols, rows int) error {
	resp, err := c.send(Request{
		Action: "resize",
		Name:   name,
		Cols:   cols,
		Rows:   rows,
	})
	if err != nil {
		return err
	}
	if !resp.Success {
		return fmt.Errorf("%s", resp.Error)
	}
	return nil
}

func (c *Client) Info(name string) (*InfoResponse, error) {
	resp, err := c.send(Request{
		Action: "info",
		Name:   name,
	})
	if err != nil {
		return nil, err
	}
	if !resp.Success {
		return nil, fmt.Errorf("%s", resp.Error)
	}

	data, _ := json.Marshal(resp.Data)
	var result InfoResponse
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}
	return &result, nil
}

func (c *Client) Search(req SearchRequest) (*SearchResponse, error) {
	resp, err := c.send(Request{
		Action:     "search",
		Name:       req.Name,
		Pattern:    req.Pattern,
		Before:     req.Before,
		After:      req.After,
		IgnoreCase: req.IgnoreCase,
		StripANSI:  req.StripANSI,
	})
	if err != nil {
		return nil, err
	}
	if !resp.Success {
		return nil, fmt.Errorf("%s", resp.Error)
	}

	data, _ := json.Marshal(resp.Data)
	var result SearchResponse
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}
	return &result, nil
}

func (c *Client) ReadWithCursor(name, mode, cursor string, headLines, tailLines int) (string, int, error) {
	resp, err := c.send(Request{
		Action:    "read",
		Name:      name,
		Mode:      mode,
		Cursor:    cursor,
		HeadLines: headLines,
		TailLines: tailLines,
	})
	if err != nil {
		return "", 0, err
	}
	if !resp.Success {
		return "", 0, fmt.Errorf("%s", resp.Error)
	}

	data, err := extractMapData(resp)
	if err != nil {
		return "", 0, err
	}

	output, ok := data["output"].(string)
	if !ok {
		return "", 0, fmt.Errorf("missing or invalid output field")
	}
	posFloat, ok := data["position"].(float64)
	if !ok {
		return "", 0, fmt.Errorf("missing or invalid position field")
	}
	return output, int(posFloat), nil
}

func (c *Client) send(req Request) (*Response, error) {
	return c.sendContext(context.Background(), req)
}

func (c *Client) sendContext(ctx context.Context, req Request) (*Response, error) {
	sockPath, err := c.socketPath()
	if err != nil {
		return nil, err
	}
	if err := runtimeDirectory(filepath.Dir(sockPath), false); err != nil {
		return nil, err
	}
	if _, err := ownedSocket(sockPath); err != nil {
		return nil, err
	}
	timeout := ClientDeadline
	if req.Action == "ping" {
		timeout = 250 * time.Millisecond
	}
	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	conn.SetDeadline(time.Now().Add(timeout))

	req.Version = ProtocolVersion

	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return nil, err
	}

	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return nil, err
	}

	return &resp, nil
}

func extractMapData(resp *Response) (map[string]interface{}, error) {
	if resp.Data == nil {
		return nil, fmt.Errorf("response has no data")
	}
	data, ok := resp.Data.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("unexpected response format: %T", resp.Data)
	}
	return data, nil
}
