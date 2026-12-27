package wait

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestForOutput_PatternIgnoresEcho(t *testing.T) {
	const input = "echo DONE"
	for name, test := range map[string]struct {
		output  string
		matched bool
	}{
		"echo only":      {"echo DONE\r\n", false},
		"result":         {"echo DONE\r\nDONE\r\n", true},
		"no echo":        {"DONE\r\n", true},
		"echo off":       {"/tmp/echo DONE\r\n", true},
		"echo off, edit": {"\x1b[?2004l\r/tmp/echo DONE\r\n", true},
		"partial echo":   {"echo DO", false},
		"no line end":    {"echo DONE", false},
		"highlighting":   {"e\becho \x1b[32mDONE\x1b[39m\r\n", false},
		"bash wrap":      {"echo DO \rNE\r\n", false},
		"after wrap":     {"echo DO \rNE\r\nDONE", true},
		"zsh wrap":       {"e\becho D \r\x1b[KO\rONE\x1b[?2004l\r\r\n", false},
		"zsh redraw":     {"e\becho DONE DONE\x1b[?2004l\r\r\n", false},
		"after redraw":   {"e\becho DONE DONE\x1b[?2004l\r\r\nDONE\r\n", true},
		"fish mark":      {"\x1b[A> echo \r\x1b[7C\x1b[?2004lDONE\r\n\x1b[m\x1b]133;C;cmdline_url=echo%20DONE\x1b\\\x1b]0;echo DONE\x1b\\\x1b[m\r", false},
		"after mark":     {"\x1b[A> echo DONE\r\n\x1b]133;C;cmdline_url=echo%20DONE\x1b\\\x1b[m\rDONE\r\n", true},
		"open mark":      {"echo DONE\r\n\x1b[m\x1b]133;C;cmdline_url=echo%20DONE", false},
		"open title":     {"echo DONE\r\n\x1b]0;echo DONE", false},
		"echo off, same": {"echo DONE result\r\n", true},
		"other editor":   {"DONE\x1b[?2004l", true},
		"python":         {"ec\x1b[2D\x1b[31mecho\x1b[0m DONE\x1b[4D\n\r\x1b[?2004l", false},
		"python result":  {"echo D\\\r\nONE\n\r\x1b[?2004lDONE\r\n", true},
		"node redraw":    {"echo DO\x1b[1G\x1b[0J> echo DO \x1b[1GNE\r\r\n", false},
		"node result":    {"echo DO\x1b[1G\x1b[0J> echo DO \x1b[1GNE\r\r\nDONE\r\n", true},
		"colored result": {"echo DONE\r\n\x1b[31mDONE\x1b[0m", true},
	} {
		read := func(start int) (Output, error) { return rangeFixture(test.output, len(test.output), start), nil }
		_, _, err := ForOutput(context.Background(), read, Config{
			Pattern: "DONE", SettleMs: 20, TimeoutSec: 2, PollInterval: 5 * time.Millisecond, EchoedInput: input,
		})
		if test.matched != (err == nil) || (err != nil && !errors.Is(err, ErrNoMatch)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
