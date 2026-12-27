package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sync"

	"github.com/schovi/shelli/internal/daemon"
	"github.com/schovi/shelli/internal/escape"
	"github.com/schovi/shelli/internal/wait"
)

const (
	instructions = "Terminal sessions that stay alive between calls and can be shared between agents. " +
		"Use them for SSH, REPLs, database CLIs, debuggers, programs that ask questions or need a real terminal, processes to watch, and full-screen apps. " +
		"Use your normal shell tool for commands that just run and exit. " +
		"create starts a program and returns its first output. exec types a line and returns the output. " +
		"send presses keys, such as arrows or Ctrl+C. Use send, not exec, in full-screen apps. " +
		"read gets later output. " +
		"When you are done, remove the session with manage and action kill, even if its program already ended. " +
		"If you load tools on demand, load create, exec, send, read and manage together."

	execSettleMs      = 2000
	sendSettleMs      = 500
	defaultTimeoutSec = 10
)

type toolHandler func(context.Context, json.RawMessage) (*CallToolResult, error)

type toolEntry struct {
	def     ToolDef
	handler toolHandler
}

type ToolRegistry struct {
	client  *daemon.Client
	entries []toolEntry
	startup sync.Mutex
}

func (r *ToolRegistry) register(name, description string, schema map[string]interface{}, handler toolHandler) {
	r.entries = append(r.entries, toolEntry{
		def:     ToolDef{Name: name, Description: description, InputSchema: schema},
		handler: handler,
	})
}

func property(kind, description string) map[string]interface{} {
	schema := map[string]interface{}{"type": kind}
	if description != "" {
		schema["description"] = description
	}
	return schema
}

func stringList(description string) map[string]interface{} {
	schema := property("array", description)
	schema["items"] = property("string", "")
	return schema
}

func object(properties map[string]interface{}, required ...string) map[string]interface{} {
	schema := map[string]interface{}{"type": "object", "properties": properties}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

var (
	waitPatternSchema = property("string", "Wait for this regex, not for a prompt. Silence ends the wait only with settle_ms")
	stripSchema       = property("boolean", "Remove colors and control codes. Default true")
	limitSchema       = property("integer", "Default 50000. Longer output loses its middle")
)

var createSchema = object(map[string]interface{}{
	"name":          property("string", "New session name: letters, digits, dots, dashes, underscores"),
	"command":       property("string", "Program to run, such as python3 or ssh user@host. Default: the user's shell"),
	"cwd":           property("string", "Working directory"),
	"env":           stringList("KEY=VALUE items"),
	"cols":          property("integer", "Default 80"),
	"rows":          property("integer", "Default 24"),
	"tui":           property("boolean", "Set for full-screen apps such as vim or htop. Calls then return the current screen"),
	"if_not_exists": property("boolean", "Reuse a running session with this name"),
	"settle_ms":     property("integer", "Without a prompt, return after this much silence. Default 2000, tui 500"),
	"wait_pattern":  waitPatternSchema,
	"timeout_sec":   property("integer", "Default 10"),
}, "name")

var execSchema = object(map[string]interface{}{
	"name":             property("string", ""),
	"input":            property("string", "Literal line to type. Enter is added"),
	"settle_ms":        property("integer", "Without a prompt, return after this much silence. Raise it for slow, quiet commands. Default 2000"),
	"wait_pattern":     waitPatternSchema,
	"timeout_sec":      property("integer", "Default 10"),
	"strip_ansi":       stripSchema,
	"max_output_bytes": limitSchema,
}, "name", "input")

var sendSchema = object(map[string]interface{}{
	"name":             property("string", ""),
	"inputs":           stringList(`Keystrokes, one terminal write per item. Escapes: \r Enter, \e Esc, \e[A \e[B \e[C \e[D arrows, \x03 Ctrl+C, \\ backslash. Example: ["hello", "\\r"]`),
	"settle_ms":        property("integer", "Without a prompt, return after this much silence. Default 500"),
	"wait_pattern":     waitPatternSchema,
	"timeout_sec":      property("integer", "Default 10"),
	"strip_ansi":       stripSchema,
	"max_output_bytes": limitSchema,
}, "name", "inputs")

var readSchema = object(map[string]interface{}{
	"name":             property("string", ""),
	"settle_ms":        property("integer", "Wait for new output, then return at a prompt or after this much silence"),
	"wait_pattern":     property("string", "Wait until this regex matches the new output"),
	"timeout_sec":      property("integer", "Limit for settle_ms and wait_pattern. Default 10"),
	"all":              property("boolean", "Return all kept output"),
	"head":             property("integer", "Return the first N lines of all output"),
	"tail":             property("integer", "Return the last N lines of all output"),
	"search":           property("string", "Return only lines of all output that match this regex, with line numbers"),
	"context":          property("integer", "Lines to show around each search match"),
	"cursor":           property("string", "Your own named read position, for sessions that several agents read"),
	"strip_ansi":       stripSchema,
	"max_output_bytes": limitSchema,
}, "name")

var listSchema = object(map[string]interface{}{
	"name": property("string", "Show details of this session only"),
})

var manageSchema = object(map[string]interface{}{
	"name": property("string", ""),
	"action": map[string]interface{}{
		"type":        "string",
		"enum":        []string{"stop", "kill", "clear", "resize"},
		"description": "stop: end the process, keep its output. kill: end it and delete the session. clear: delete the output only. resize: set cols, rows or both",
	},
	"cols": property("integer", ""),
	"rows": property("integer", ""),
}, "name", "action")

func NewToolRegistry() *ToolRegistry {
	r := &ToolRegistry{client: daemon.NewClient()}
	r.register("create", "Start a persistent terminal session and return its first output or screen.", createSchema, r.callCreate)
	r.register("exec", "Type a line, press Enter, and return the output when the prompt is back. For single keys and full-screen apps, use send.", execSchema, r.callExec)
	r.register("send", "Press keys and return the resulting output or screen. Use it for control keys, arrows, full-screen apps, and answers without Enter.", sendSchema, r.callSend)
	r.register("read", "Return output that no earlier call returned. For a tui session, return the current screen.", readSchema, r.callRead)
	r.register("list", "List sessions with their state and command.", listSchema, r.callList)
	r.entries[len(r.entries)-1].def.Annotations = map[string]bool{"readOnlyHint": true}
	r.register("manage", "Stop, kill, clear, or resize a session.", manageSchema, r.callManage)
	return r
}

func (r *ToolRegistry) List() []ToolDef {
	defs := make([]ToolDef, len(r.entries))
	for i, e := range r.entries {
		defs[i] = e.def
	}
	return defs
}

func (r *ToolRegistry) handler(name string) toolHandler {
	for _, entry := range r.entries {
		if entry.def.Name == name {
			return entry.handler
		}
	}
	return nil
}

func (r *ToolRegistry) call(ctx context.Context, handler toolHandler, args json.RawMessage) (*CallToolResult, error) {
	if r.client != nil {
		r.startup.Lock()
		err := r.client.EnsureDaemon()
		r.startup.Unlock()
		if err != nil {
			return nil, fmt.Errorf("daemon: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return handler(ctx, args)
}

// parseArgs rejects unknown arguments, so a wrong name does not silently change what a call does.
func parseArgs(data json.RawMessage, target any) error {
	if len(data) == 0 {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("parse args: %w", err)
	}
	return nil
}

type CreateArgs struct {
	Name        string   `json:"name"`
	Command     string   `json:"command"`
	Env         []string `json:"env"`
	Cwd         string   `json:"cwd"`
	Cols        int      `json:"cols"`
	Rows        int      `json:"rows"`
	TUI         bool     `json:"tui"`
	IfNotExists bool     `json:"if_not_exists"`
	OutputArgs
}

func (r *ToolRegistry) callCreate(ctx context.Context, args json.RawMessage) (*CallToolResult, error) {
	var a CreateArgs
	if err := parseArgs(args, &a); err != nil {
		return nil, err
	}
	if err := a.validate(); err != nil {
		return nil, err
	}
	if _, err := regexp.Compile(a.WaitPattern); err != nil {
		return nil, fmt.Errorf("invalid pattern: %w", err)
	}
	_, err := r.client.Create(a.Name, daemon.CreateOptions{
		Command:     a.Command,
		Env:         a.Env,
		Cwd:         a.Cwd,
		Cols:        a.Cols,
		Rows:        a.Rows,
		TUIMode:     a.TUI,
		IfNotExists: a.IfNotExists,
	})
	if err != nil {
		return nil, err
	}

	options := daemon.WaitOptions{
		WaitPattern: a.WaitPattern, TimeoutSec: a.TimeoutSec, Unread: true,
		// A new full-screen app draws something, so wait for it.
		AllowNoOutput: !a.TUI || a.IfNotExists,
	}
	if a.WaitPattern == "" {
		options.WaitPrompt = true
		options.SettleMs = execSettleMs
		if a.TUI {
			options.SettleMs = sendSettleMs
		}
	}
	if a.SettleMs != nil {
		options.SettleMs = *a.SettleMs
	}
	if options.TimeoutSec == 0 {
		options.TimeoutSec = defaultTimeoutSec
	}
	output, end, err := r.client.WaitRead(ctx, a.Name, "", options)
	result, err := r.outputResult(a.Name, "", output, end, a.OutputArgs, err)
	if err != nil {
		return nil, fmt.Errorf("session %q started, but its output is not available: %w", a.Name, err)
	}
	if info, err := r.client.Info(a.Name); err == nil && info.ExitCode != nil {
		result.addExitCode(*info.ExitCode)
	}
	return result, nil
}

type OutputArgs struct {
	SettleMs       *int   `json:"settle_ms"`
	WaitPattern    string `json:"wait_pattern"`
	TimeoutSec     int    `json:"timeout_sec"`
	StripAnsi      *bool  `json:"strip_ansi"`
	MaxOutputBytes *int   `json:"max_output_bytes"`
}

func (a *OutputArgs) validate() error {
	if a.MaxOutputBytes != nil && *a.MaxOutputBytes <= 0 {
		return fmt.Errorf("max_output_bytes must be a positive integer")
	}
	if a.SettleMs != nil && *a.SettleMs <= 0 {
		return fmt.Errorf("settle_ms must be a positive integer")
	}
	return nil
}

func (a *OutputArgs) result(output string, note error) *CallToolResult {
	limit := defaultMaxOutputBytes
	if a.MaxOutputBytes != nil {
		limit = *a.MaxOutputBytes
	}
	return outputResult(output, limit, a.StripAnsi == nil || *a.StripAnsi, note)
}

type ExecArgs struct {
	Name  string `json:"name"`
	Input string `json:"input"`
	OutputArgs
}

func (r *ToolRegistry) callExec(ctx context.Context, args json.RawMessage) (*CallToolResult, error) {
	a := ExecArgs{}
	if err := parseArgs(args, &a); err != nil {
		return nil, err
	}
	if err := a.validate(); err != nil {
		return nil, err
	}

	return r.exec(ctx, a.Name, daemon.ExecOptions{Input: a.Input}, a.OutputArgs, execSettleMs)
}

type SendArgs struct {
	Name   string   `json:"name"`
	Inputs []string `json:"inputs"`
	OutputArgs
}

func (r *ToolRegistry) callSend(ctx context.Context, args json.RawMessage) (*CallToolResult, error) {
	var a SendArgs
	if err := parseArgs(args, &a); err != nil {
		return nil, err
	}
	if err := a.validate(); err != nil {
		return nil, err
	}
	if len(a.Inputs) == 0 {
		return nil, fmt.Errorf("inputs is required")
	}
	keys := make([]string, len(a.Inputs))
	for i, input := range a.Inputs {
		processed, err := escape.Interpret(input)
		if err != nil {
			return nil, fmt.Errorf("interpret escape sequences: %w", err)
		}
		keys[i] = processed
	}
	return r.exec(ctx, a.Name, daemon.ExecOptions{Keys: keys}, a.OutputArgs, sendSettleMs)
}

func (r *ToolRegistry) exec(ctx context.Context, name string, options daemon.ExecOptions, args OutputArgs, settleMs int) (*CallToolResult, error) {
	options.WaitPattern = args.WaitPattern
	options.TimeoutSec = args.TimeoutSec
	options.AllowNoOutput = true
	options.Unread = true
	if args.WaitPattern == "" {
		options.WaitPrompt = true
		options.SettleMs = settleMs
	}
	if args.SettleMs != nil {
		options.SettleMs = *args.SettleMs
	}
	result, err := r.client.Exec(ctx, name, options)
	if result == nil {
		return nil, err
	}
	response, err := r.outputResult(name, "", result.Output, result.Position, args, err)
	if response != nil && result.ExitCode != nil {
		response.addExitCode(*result.ExitCode)
	}
	return response, err
}

func (r *ToolRegistry) outputResult(name, cursor, output string, end int, args OutputArgs, waitErr error) (*CallToolResult, error) {
	if output == "" {
		if waitErr != nil && !errors.Is(waitErr, wait.ErrTimeout) && !errors.Is(waitErr, wait.ErrNoPrompt) && !errors.Is(waitErr, wait.ErrNoMatch) {
			return nil, waitErr
		}
		// A full-screen app always has a current screen, even when nothing changed.
		if tui, err := r.client.IsTUI(name); err == nil && tui {
			if output, _, err = r.client.Read(name, daemon.ReadModeAll, 0, 0); err != nil {
				return nil, err
			}
		}
	}
	result := args.result(output, waitErr)
	result.delivered = func() {
		// Without this step the next read only repeats output.
		_ = r.client.MarkRead(name, cursor, end)
	}
	return result, nil
}

type ReadArgs struct {
	Name    string `json:"name"`
	All     bool   `json:"all"`
	Head    int    `json:"head"`
	Tail    int    `json:"tail"`
	Search  string `json:"search"`
	Context int    `json:"context"`
	Cursor  string `json:"cursor"`
	OutputArgs
}

func (a *ReadArgs) validate() error {
	if err := a.OutputArgs.validate(); err != nil {
		return err
	}
	if a.Head < 0 || a.Tail < 0 || a.Context < 0 {
		return fmt.Errorf("head, tail, and context must not be negative")
	}
	selected := 0
	for _, used := range []bool{a.All, a.Head > 0, a.Tail > 0, a.Search != ""} {
		if used {
			selected++
		}
	}
	if selected > 1 {
		return fmt.Errorf("use only one of all, head, tail, and search")
	}
	blocking := a.WaitPattern != "" || a.SettleMs != nil
	if blocking && (a.All || a.Search != "") {
		return fmt.Errorf("all and search do not wait. Call read with settle_ms or wait_pattern first")
	}
	return nil
}

func (r *ToolRegistry) callRead(ctx context.Context, args json.RawMessage) (*CallToolResult, error) {
	var a ReadArgs
	if err := parseArgs(args, &a); err != nil {
		return nil, err
	}
	if err := a.validate(); err != nil {
		return nil, err
	}

	settleMs := 0
	if a.SettleMs != nil {
		settleMs = *a.SettleMs
	}

	switch {
	case a.Search != "":
		response, err := r.client.Search(daemon.SearchRequest{
			Name: a.Name, Pattern: a.Search, Before: a.Context, After: a.Context,
			StripANSI: a.StripAnsi == nil || *a.StripAnsi,
		})
		if err != nil {
			return nil, err
		}
		return a.result(formatMatches(response), nil), nil

	case a.WaitPattern != "" || settleMs > 0:
		timeoutSec := a.TimeoutSec
		if timeoutSec == 0 {
			timeoutSec = defaultTimeoutSec
		}
		tui, err := r.client.IsTUI(a.Name)
		if err != nil {
			return nil, err
		}
		output, end, err := r.client.WaitRead(ctx, a.Name, a.Cursor, daemon.WaitOptions{
			WaitPattern: a.WaitPattern, SettleMs: settleMs, WaitPrompt: a.WaitPattern == "", TimeoutSec: timeoutSec, AllowNoOutput: tui, Unread: true,
		})
		if a.Head > 0 || a.Tail > 0 {
			output = daemon.LimitLines(output, a.Head, a.Tail)
		}
		return r.outputResult(a.Name, a.Cursor, output, end, a.OutputArgs, err)
	}

	if a.Head > 0 || a.Tail > 0 {
		output, _, err := r.client.ReadWithCursor(a.Name, daemon.ReadModeAll, a.Cursor, a.Head, a.Tail)
		if err != nil {
			return nil, err
		}
		return a.result(output, nil), nil
	}

	var output string
	var end int
	var err error
	if a.All {
		output, end, err = r.client.ReadWithCursor(a.Name, daemon.ReadModeAll, a.Cursor, 0, 0)
	} else {
		output, end, err = r.client.Unread(ctx, a.Name, a.Cursor)
	}
	if err != nil {
		return nil, err
	}
	return r.outputResult(a.Name, a.Cursor, output, end, a.OutputArgs, nil)
}

type ListArgs struct {
	Name string `json:"name"`
}

func (r *ToolRegistry) callList(_ context.Context, args json.RawMessage) (*CallToolResult, error) {
	var a ListArgs
	if err := parseArgs(args, &a); err != nil {
		return nil, err
	}
	if a.Name != "" {
		info, err := r.client.Info(a.Name)
		if err != nil {
			return nil, err
		}
		return jsonResult(info), nil
	}
	sessions, err := r.client.List()
	if err != nil {
		return nil, err
	}
	return jsonResult(sessions), nil
}

type ManageArgs struct {
	Name   string `json:"name"`
	Action string `json:"action"`
	Cols   int    `json:"cols"`
	Rows   int    `json:"rows"`
}

func (r *ToolRegistry) callManage(_ context.Context, args json.RawMessage) (*CallToolResult, error) {
	var a ManageArgs
	if err := parseArgs(args, &a); err != nil {
		return nil, err
	}
	if a.Action != "resize" && (a.Cols != 0 || a.Rows != 0) {
		return nil, fmt.Errorf("cols and rows work only with action resize")
	}

	var err error
	switch a.Action {
	case "stop":
		err = r.client.Stop(a.Name)
	case "kill":
		err = r.client.Kill(a.Name)
	case "clear":
		err = r.client.Clear(a.Name)
	case "resize":
		if a.Cols <= 0 && a.Rows <= 0 {
			return nil, fmt.Errorf("resize needs cols, rows, or both")
		}
		err = r.client.Resize(a.Name, a.Cols, a.Rows)
	default:
		return nil, fmt.Errorf("action must be stop, kill, clear, or resize")
	}
	if err != nil {
		return nil, err
	}
	return textResult(a.Action + " done"), nil
}
