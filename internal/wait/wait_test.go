package wait

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestForOutput_PatternMatch(t *testing.T) {
	output := "loading...\nready\n"
	readFn := func(start int) (Output, error) {
		return rangeFixture(output, len(output), start), nil
	}

	cfg := Config{
		Pattern:       "ready",
		TimeoutSec:    1,
		StartPosition: 0,
	}

	got, pos, err := ForOutput(context.Background(), readFn, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(got, "ready") {
		t.Errorf("expected output to contain 'ready', got %q", got)
	}
	if pos != len(output) {
		t.Errorf("expected position %d, got %d", len(output), pos)
	}
}

func TestForOutput_PatternTimeout(t *testing.T) {
	readFn := func(start int) (Output, error) {
		return rangeFixture("waiting...", 10, start), nil
	}

	cfg := Config{
		Pattern:       "never-match",
		TimeoutSec:    1,
		StartPosition: 0,
		PollInterval:  10 * time.Millisecond,
	}

	_, _, err := ForOutput(context.Background(), readFn, cfg)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !strings.Contains(err.Error(), "timeout") {
		t.Errorf("expected timeout error, got %v", err)
	}
}

func TestForOutput_SettleMode(t *testing.T) {
	callCount := 0
	readFn := func(start int) (Output, error) {
		callCount++
		return rangeFixture("output", 6, start), nil
	}

	cfg := Config{
		SettleMs:      50,
		TimeoutSec:    2,
		StartPosition: 0,
		PollInterval:  10 * time.Millisecond,
	}

	got, pos, err := ForOutput(context.Background(), readFn, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "output" {
		t.Errorf("expected 'output', got %q", got)
	}
	if pos != 6 {
		t.Errorf("expected position 6, got %d", pos)
	}
}

func TestForOutput_InvalidPattern(t *testing.T) {
	readFn := func(start int) (Output, error) {
		return rangeFixture("test", 4, start), nil
	}

	cfg := Config{
		Pattern:    "[invalid",
		TimeoutSec: 1,
	}

	_, _, err := ForOutput(context.Background(), readFn, cfg)
	if err == nil {
		t.Fatal("expected error for invalid pattern")
	}
	if !strings.Contains(err.Error(), "invalid pattern") {
		t.Errorf("expected 'invalid pattern' error, got %v", err)
	}
}

func TestForOutput_ReadError(t *testing.T) {
	readErr := errors.New("read failed")
	readFn := func(int) (Output, error) {
		return Output{}, readErr
	}

	cfg := Config{
		Pattern:    "test",
		TimeoutSec: 1,
	}

	_, _, err := ForOutput(context.Background(), readFn, cfg)
	if !errors.Is(err, readErr) {
		t.Errorf("expected read error, got %v", err)
	}
}

func TestForOutput_StartPositionOffset(t *testing.T) {
	output := "old outputnew output"
	readFn := func(start int) (Output, error) {
		return rangeFixture(output, len(output), start), nil
	}

	cfg := Config{
		Pattern:       "new",
		TimeoutSec:    1,
		StartPosition: 10,
	}

	got, _, err := ForOutput(context.Background(), readFn, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "new output" {
		t.Errorf("expected 'new output', got %q", got)
	}
}

func TestForOutput_DefaultPollInterval(t *testing.T) {
	if DefaultPollInterval != 50*time.Millisecond {
		t.Errorf("expected default poll interval 50ms, got %v", DefaultPollInterval)
	}
}

func TestForOutput_PositionRegression_Settle(t *testing.T) {
	callCount := 0
	readFn := func(start int) (Output, error) {
		callCount++
		if callCount <= 2 {
			return rangeFixture(strings.Repeat("x", 1000), 1000, start), nil
		}
		return rangeFixture("new content after truncation", 20, start), nil
	}

	cfg := Config{
		SettleMs:      50,
		TimeoutSec:    2,
		StartPosition: 1000,
		PollInterval:  10 * time.Millisecond,
	}

	got, pos, err := ForOutput(context.Background(), readFn, cfg)
	if err != nil {
		t.Fatalf("expected success after position regression, got error: %v", err)
	}
	if pos != 20 {
		t.Errorf("expected position 20, got %d", pos)
	}
	if got != "new content after truncation" {
		t.Errorf("expected truncated output, got %q", got)
	}
}

func TestForOutput_PositionRegression_Pattern(t *testing.T) {
	callCount := 0
	readFn := func(start int) (Output, error) {
		callCount++
		if callCount <= 2 {
			return rangeFixture(strings.Repeat("x", 1000), 1000, start), nil
		}
		return rangeFixture("prompt> ready", 13, start), nil
	}

	cfg := Config{
		Pattern:       "ready",
		TimeoutSec:    2,
		StartPosition: 1000,
		PollInterval:  10 * time.Millisecond,
	}

	got, pos, err := ForOutput(context.Background(), readFn, cfg)
	if err != nil {
		t.Fatalf("expected pattern match after position regression, got error: %v", err)
	}
	if pos != 13 {
		t.Errorf("expected position 13, got %d", pos)
	}
	if !strings.Contains(got, "ready") {
		t.Errorf("expected output containing 'ready', got %q", got)
	}
}

func TestForOutput_PatternMatchWithLargeStartPosition(t *testing.T) {
	callCount := 0
	readFn := func(start int) (Output, error) {
		callCount++
		return rangeFixture("line1\nline2\nready\n", 18, start), nil
	}
	cfg := Config{
		Pattern:       "ready",
		TimeoutSec:    1,
		StartPosition: 0,
	}
	got, _, err := ForOutput(context.Background(), readFn, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(got, "ready") {
		t.Errorf("expected output containing 'ready', got %q", got)
	}
}

func TestForOutput_SizeFunc_SkipsReadWhenUnchanged(t *testing.T) {
	readCount := 0
	readFn := func(start int) (Output, error) {
		readCount++
		return rangeFixture("output ready", 12, start), nil
	}
	sizeFunc := func() (int, bool, error) {
		return 12, false, nil
	}
	cfg := Config{
		Pattern:       "ready",
		TimeoutSec:    1,
		StartPosition: 0,
		PollInterval:  10 * time.Millisecond,
		SizeFunc:      sizeFunc,
	}
	_, _, err := ForOutput(context.Background(), readFn, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if readCount > 2 {
		t.Errorf("expected readFn called <=2 times, got %d", readCount)
	}
}

func TestForOutput_SettleWithSize(t *testing.T) {
	reads := 0
	output, _, err := ForOutput(context.Background(), func(start int) (Output, error) {
		reads++
		return rangeFixture("done", 4, start), nil
	}, Config{
		SettleMs: 20, TimeoutSec: 1, PollInterval: 5 * time.Millisecond,
		SizeFunc: func() (int, bool, error) { return 4, false, nil },
	})
	if err != nil || output != "done" || reads != 1 {
		t.Fatalf("output = %q, reads = %d, error = %v", output, reads, err)
	}
}

func TestForOutput_PatternWithEscapeCodes(t *testing.T) {
	output := ">>> \x1b[0m\x1b[?2004h"
	for _, pattern := range []string{`>>> $`, `\[\?2004h$`} {
		got, _, err := ForOutput(context.Background(), func(start int) (Output, error) {
			return rangeFixture(output, len(output), start), nil
		}, Config{Pattern: pattern, TimeoutSec: 1})
		if err != nil || got != output {
			t.Fatalf("pattern %q: output = %q, error = %v", pattern, got, err)
		}
	}
}

func rangeFixture(text string, position, start int) Output {
	if position < start {
		start = 0
	}
	return Output{Text: text[min(start, len(text)):], Position: position, Start: start}
}

func TestForOutput_PatternIgnoresEcho(t *testing.T) {
	for name, test := range map[string]struct {
		output  string
		matched bool
	}{
		"echo only":       {"$ echo DONE\r\n", false},
		"line editor":     {"$ e\becho \x1b[32mDONE\x1b[39m\r\n", false},
		"result":          {"$ echo DONE\r\nDONE\r\n", true},
		"no echo":         {"DONE\r\n", true},
		"different input": {"$ other DONE\r\n", true},
	} {
		read := func(start int) (Output, error) { return rangeFixture(test.output, len(test.output), start), nil }
		_, _, err := ForOutput(context.Background(), read, Config{
			Pattern: "DONE", SettleMs: 50, TimeoutSec: 2, PollInterval: 5 * time.Millisecond, EchoedInput: "echo DONE",
		})
		if test.matched != (err == nil) || (err != nil && !errors.Is(err, ErrNoMatch)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
