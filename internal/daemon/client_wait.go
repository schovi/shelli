package daemon

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/schovi/shelli/internal/wait"
)

type outputPosition struct {
	size          int
	read          int
	lastInput     int
	stopped       bool
	tuiMode       bool
	supportsRange bool
}

func (c *Client) Size(name string) (int, error) {
	position, err := c.size(context.Background(), name, "", "")
	return position.size, err
}

// IsTUI reports if the session keeps a screen and not a log.
func (c *Client) IsTUI(name string) (bool, error) {
	position, err := c.size(context.Background(), name, "", "")
	return position.tuiMode, err
}

func (c *Client) size(ctx context.Context, name, mode, cursor string) (outputPosition, error) {
	data, err := c.waitRequest(ctx, Request{Action: "size", Name: name, Mode: mode, Cursor: cursor})
	if err != nil {
		return outputPosition{}, err
	}
	size, ok := data["size"].(float64)
	if !ok {
		return outputPosition{}, fmt.Errorf("missing size field")
	}
	read, _ := data["read_position"].(float64)
	lastInput, supportsRange := data["last_input_position"].(float64)
	tuiMode, _ := data["tui_mode"].(bool)
	return outputPosition{
		size: int(size), read: int(read), lastInput: int(lastInput),
		stopped: data["state"] == string(StateStopped), tuiMode: tuiMode, supportsRange: supportsRange,
	}, nil
}

type WaitOptions struct {
	WaitPattern string
	SettleMs    int
	WaitPrompt  bool
	TimeoutSec  int
	// AllowNoOutput ends the wait after SettleMs even if nothing changed.
	AllowNoOutput bool
	// Unread also returns older output after the read position, and leaves that position to MarkRead.
	Unread bool

	echoedInput string
}

type ExecOptions struct {
	Input string
	// Keys replaces Input. Each item is one write without a newline.
	Keys        []string
	SettleMs    int
	WaitPattern string
	WaitPrompt  bool
	TimeoutSec  int
	SettleSet   bool
	// AllowNoOutput and Unread work as in WaitOptions.
	AllowNoOutput bool
	Unread        bool
}

type ExecResult struct {
	Input    string
	Output   string
	Position int
	// ExitCode is set when the program ended during the wait.
	ExitCode *int
}

func (c *Client) Exec(ctx context.Context, name string, opts ExecOptions) (*ExecResult, error) {
	if _, err := regexp.Compile(opts.WaitPattern); err != nil {
		return nil, fmt.Errorf("invalid pattern: %w", err)
	}
	position, err := c.size(ctx, name, readModeFrom, "")
	if err != nil {
		return nil, err
	}
	opts.WaitPrompt, err = position.usePromptWait(opts.WaitPrompt, opts.SettleMs)
	if err != nil {
		return nil, err
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	writes, newline := opts.Keys, false
	if len(writes) == 0 {
		writes, newline = []string{opts.Input}, true
	}
	start := position.size
	for i, write := range writes {
		response, err := c.sendInput(name, write, newline)
		if err != nil {
			return nil, err
		}
		if data, ok := response.Data.(map[string]any); ok && i == 0 {
			if sentAt, ok := data["start_position"].(float64); ok {
				start = int(sentAt)
			}
		}
	}

	settleMs := opts.SettleMs
	if opts.WaitPattern == "" && !opts.WaitPrompt && settleMs == 0 && !opts.SettleSet {
		settleMs = 500
	}
	timeoutSec := opts.TimeoutSec
	if timeoutSec == 0 {
		timeoutSec = 10
	}

	typed := strings.Join(writes, "")
	if position.tuiMode || (!newline && !strings.ContainsAny(typed, "\r\n")) {
		typed = ""
	}

	output, end, exitCode, err := c.waitForOutput(ctx, name, start, WaitOptions{
		WaitPattern: opts.WaitPattern, SettleMs: settleMs, WaitPrompt: opts.WaitPrompt, TimeoutSec: timeoutSec,
		AllowNoOutput: opts.AllowNoOutput, echoedInput: typed,
	})
	if exitCode != nil && errors.Is(err, wait.ErrSessionExited) {
		err = fmt.Errorf("%w (exit code %d)", err, *exitCode)
	}
	if opts.Unread {
		var readErr error
		if output, end, readErr = c.includeUnread(ctx, name, "", position, start, output, end); readErr != nil {
			return nil, readErr
		}
	}
	return &ExecResult{Input: opts.Input, Output: output, Position: end, ExitCode: exitCode}, err
}

func (c *Client) WaitRead(ctx context.Context, name, cursor string, opts WaitOptions) (string, int, error) {
	if _, err := regexp.Compile(opts.WaitPattern); err != nil {
		return "", 0, fmt.Errorf("invalid pattern: %w", err)
	}
	position, err := c.size(ctx, name, readModeFrom, cursor)
	if err != nil {
		return "", 0, err
	}
	opts.WaitPrompt, err = position.usePromptWait(opts.WaitPrompt, opts.SettleMs)
	if err != nil {
		return "", 0, err
	}
	start := position.size
	switch {
	case opts.WaitPrompt && opts.SettleMs == 0:
		start = position.lastInput
	case position.supportsRange:
		start = max(position.read, position.lastInput)
	}
	output, end, _, waitErr := c.waitForOutput(ctx, name, start, opts)
	if err := ctx.Err(); err != nil {
		return output, end, err
	}
	if opts.Unread {
		output, end, err = c.includeUnread(ctx, name, cursor, position, start, output, end)
		if err != nil {
			return "", 0, err
		}
		return output, end, waitErr
	}
	if waitErr != nil && !errors.Is(waitErr, wait.ErrNoPrompt) && !errors.Is(waitErr, wait.ErrNoMatch) {
		return output, end, waitErr
	}
	if position.supportsRange {
		if err := c.MarkRead(name, cursor, end); err != nil {
			return "", 0, err
		}
	} else if _, _, err := c.ReadWithCursor(name, ReadModeNew, cursor, 0, 0); err != nil {
		return "", 0, fmt.Errorf("advance read position: %w", err)
	}
	return output, end, waitErr
}

// Unread returns the output after a read position and does not move that position.
func (c *Client) Unread(ctx context.Context, name, cursor string) (string, int, error) {
	position, err := c.size(ctx, name, readModeFrom, cursor)
	if err != nil {
		return "", 0, err
	}
	if !position.supportsRange {
		return c.ReadWithCursor(name, ReadModeNew, cursor, 0, 0)
	}
	output, _, err := c.readFrom(ctx, name, position.read, false)
	return output.Text, output.Position, err
}

func (c *Client) includeUnread(ctx context.Context, name, cursor string, position outputPosition, start int, output string, end int) (string, int, error) {
	if position.tuiMode || (position.supportsRange && position.read >= start) {
		return output, end, nil
	}
	if !position.supportsRange {
		return c.ReadWithCursor(name, ReadModeNew, cursor, 0, 0)
	}
	unread, _, err := c.readFrom(ctx, name, position.read, false)
	return unread.Text, unread.Position, err
}

// MarkRead makes later reads with the cursor start at end. It never moves back.
func (c *Client) MarkRead(name, cursor string, end int) error {
	response, err := c.send(Request{Action: "read", Name: name, Mode: readModeAdvance, Cursor: cursor, StartPosition: int64(end)})
	if err != nil {
		return fmt.Errorf("advance read position: %w", err)
	}
	if !response.Success {
		return fmt.Errorf("advance read position: %s", response.Error)
	}
	return nil
}

// usePromptWait falls back to silence alone when the session cannot detect prompts and a settle time is set.
func (position outputPosition) usePromptWait(enabled bool, settleMs int) (bool, error) {
	if !enabled || (!position.tuiMode && position.supportsRange) {
		return enabled, nil
	}
	if settleMs > 0 {
		return false, nil
	}
	if position.tuiMode {
		return false, fmt.Errorf("prompt waits are not supported for TUI sessions")
	}
	return false, fmt.Errorf("prompt waits require a daemon with prompt support")
}

func (c *Client) waitForOutput(ctx context.Context, name string, start int, opts WaitOptions) (string, int, *int, error) {
	var exitCode *int
	text, end, err := wait.ForOutput(ctx, func(from int) (wait.Output, error) {
		output, code, err := c.readFrom(ctx, name, from, opts.WaitPrompt)
		exitCode = code
		return output, err
	}, wait.Config{
		Pattern: opts.WaitPattern, SettleMs: opts.SettleMs, WaitPrompt: opts.WaitPrompt,
		TimeoutSec: opts.TimeoutSec, StartPosition: start, AllowNoOutput: opts.AllowNoOutput,
		EchoedInput: opts.echoedInput,
		SizeFunc: func() (int, bool, error) {
			position, err := c.size(ctx, name, "", "")
			return position.size, position.stopped, err
		},
	})
	return text, end, exitCode, err
}

func (c *Client) readFrom(ctx context.Context, name string, from int, prompt bool) (wait.Output, *int, error) {
	data, err := c.waitRequest(ctx, Request{Action: "read", Name: name, Mode: readModeFrom, StartPosition: int64(from), WaitPrompt: prompt})
	if err != nil {
		return wait.Output{}, nil, err
	}
	text, hasText := data["output"].(string)
	position, hasPosition := data["position"].(float64)
	if !hasText || !hasPosition {
		return wait.Output{}, nil, fmt.Errorf("missing output or position field")
	}
	end := int(position)
	if start, ok := data["start_position"].(float64); ok {
		from = int(start)
		if encoded, ok := data["output_base64"].(string); ok {
			raw, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				return wait.Output{}, nil, fmt.Errorf("decode output: %w", err)
			}
			text = string(raw)
		}
	} else {
		// Older daemons treat unknown read modes as "all".
		if from > end {
			from = 0
		}
		if from == end {
			text = ""
		} else {
			text = text[min(from, len(text)):]
		}
	}
	isPrompt, _ := data["prompt"].(bool)
	var changedAt time.Time
	if timestamp, ok := data["changed_at"].(string); ok {
		changedAt, _ = time.Parse(time.RFC3339Nano, timestamp)
	}
	var exitCode *int
	if code, ok := data["exit_code"].(float64); ok {
		value := int(code)
		exitCode = &value
	}
	return wait.Output{
		Text: text, Start: from, Position: end, Stopped: data["state"] == string(StateStopped),
		Prompt: isPrompt, ChangedAt: changedAt,
	}, exitCode, nil
}

func (c *Client) waitRequest(ctx context.Context, request Request) (map[string]any, error) {
	response, err := c.sendContext(ctx, request)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	if !response.Success {
		return nil, fmt.Errorf("%s", response.Error)
	}
	return extractMapData(response)
}
