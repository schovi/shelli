package wait

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/schovi/shelli/internal/vterm"
)

const DefaultPollInterval = 50 * time.Millisecond
const promptQuietPeriod = 300 * time.Millisecond

var (
	ErrSessionExited = errors.New("session exited before pattern matched")
	ErrNoPrompt      = errors.New("no prompt")
	ErrTimeout       = errors.New("timeout")
	ErrNoMatch       = errors.New("no match")
)

var escapeSequence = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[PX^_][^\x1b]*\x1b\\|[ -/]*[0-~])`)

type Output struct {
	Text      string
	Position  int
	Start     int
	Stopped   bool
	Prompt    bool
	ChangedAt time.Time
}

type ReadFunc func(start int) (Output, error)
type SizeFunc func() (position int, stopped bool, err error)

// Config with SettleMs and WaitPrompt or Pattern also returns after the silence, with ErrNoPrompt or ErrNoMatch.
type Config struct {
	Pattern       string
	SettleMs      int
	WaitPrompt    bool
	TimeoutSec    int
	StartPosition int
	PollInterval  time.Duration
	SizeFunc      SizeFunc
	// AllowNoOutput lets SettleMs end a wait in which nothing arrived.
	AllowNoOutput bool
	// EchoedInput keeps Pattern from matching the typed command that the terminal shows.
	EchoedInput string
}

func ForOutput(ctx context.Context, read ReadFunc, cfg Config) (string, int, error) {
	var pattern *regexp.Regexp
	if cfg.Pattern != "" {
		var err error
		pattern, err = regexp.Compile(cfg.Pattern)
		if err != nil {
			return "", 0, fmt.Errorf("invalid pattern: %w", err)
		}
	}

	pollInterval := cfg.PollInterval
	if pollInterval == 0 {
		pollInterval = DefaultPollInterval
	}
	deadline := time.Now().Add(time.Duration(cfg.TimeoutSec) * time.Second)
	settlePeriod := time.Duration(cfg.SettleMs) * time.Millisecond

	output := Output{Position: cfg.StartPosition, Start: cfg.StartPosition}
	changedAt := time.Now()
	for {
		if err := ctx.Err(); err != nil {
			return output.Text, output.Position, err
		}
		readNeeded := true
		if cfg.SizeFunc != nil {
			position, stopped, err := cfg.SizeFunc()
			readNeeded = err != nil || stopped || position != output.Position
		}

		if readNeeded {
			next, err := read(output.Start)
			if err := ctx.Err(); err != nil {
				return output.Text, output.Position, err
			}
			if err != nil {
				return "", 0, err
			}
			if next.Position != output.Position || next.Start != output.Start {
				changedAt = time.Now()
			}
			output = next

			if pattern != nil && output.Position > output.Start && matches(pattern, withoutEcho(output.Text, cfg.EchoedInput)) {
				return output.Text, output.Position, nil
			}
			if output.Stopped {
				if pattern != nil {
					return output.Text, output.Position, fmt.Errorf("%w: %q", ErrSessionExited, cfg.Pattern)
				}
				return output.Text, output.Position, nil
			}
		}

		quietSince := changedAt
		if !output.ChangedAt.IsZero() {
			quietSince = output.ChangedAt
		}
		if output.Position > output.Start || cfg.AllowNoOutput {
			quiet := time.Since(quietSince)
			if cfg.WaitPrompt && output.Prompt && quiet >= promptQuietPeriod {
				return output.Text, output.Position, nil
			}
			if settlePeriod > 0 && quiet >= settlePeriod {
				if pattern != nil {
					return output.Text, output.Position, fmt.Errorf("%w for %q after %s of silence", ErrNoMatch, cfg.Pattern, settlePeriod)
				}
				if cfg.WaitPrompt {
					return output.Text, output.Position, fmt.Errorf("%w after %s of silence", ErrNoPrompt, settlePeriod)
				}
				return output.Text, output.Position, nil
			}
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		timer := time.NewTimer(min(pollInterval, remaining))
		select {
		case <-ctx.Done():
			timer.Stop()
			return output.Text, output.Position, ctx.Err()
		case <-timer.C:
		}
	}

	switch {
	case pattern != nil:
		return output.Text, output.Position, fmt.Errorf("%w waiting for pattern %q", ErrTimeout, cfg.Pattern)
	case cfg.WaitPrompt:
		return output.Text, output.Position, fmt.Errorf("%w waiting for prompt", ErrTimeout)
	default:
		return output.Text, output.Position, fmt.Errorf("%w waiting for output to settle", ErrTimeout)
	}
}

func withoutEcho(output, input string) string {
	if strings.TrimSpace(input) == "" {
		return output
	}
	line, _, _ := strings.Cut(output, "\n")
	line = strings.TrimSuffix(line, "\r")
	if strings.Contains(vterm.StripDefault(line), strings.TrimSpace(input)) {
		return output[len(line):]
	}
	return output
}

func matches(pattern *regexp.Regexp, output string) bool {
	return pattern.MatchString(output) ||
		(strings.Contains(output, "\x1b") && pattern.MatchString(escapeSequence.ReplaceAllString(output, "")))
}
