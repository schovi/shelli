package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/schovi/shelli/internal/wait"
)

func socketTestDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "shelli-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func setupTestServer(t *testing.T) (*Client, func()) {
	t.Helper()
	return setupTestServerWithStorage(t, NewMemoryStorage(1024*1024))
}

func setupTestServerWithStorage(t *testing.T, storage OutputStorage) (*Client, func()) {
	t.Helper()
	tmpDir := socketTestDir(t)
	srv, err := NewServer(
		WithStorage(storage),
		WithSocketDir(tmpDir),
	)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Start() }()

	sockPath := srv.socketPath()
	client := NewClientWithSocketPath(sockPath)

	deadline := time.Now().Add(2 * time.Second)
	for !client.Ping() {
		if time.Now().After(deadline) {
			t.Fatal("server did not start in time")
		}
		time.Sleep(10 * time.Millisecond)
	}

	cleanup := func() {
		srv.Shutdown()
		select {
		case err := <-errCh:
			if err != nil {
				t.Errorf("server error: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("server did not shut down in time")
		}
	}

	return client, cleanup
}

func waitForOutput(t *testing.T, client *Client, name string, contains string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		output, _, err := client.Read(name, "all", 0, 0)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if strings.Contains(output, contains) {
			return output
		}
		time.Sleep(50 * time.Millisecond)
	}
	output, _, _ := client.Read(name, "all", 0, 0)
	t.Fatalf("timed out waiting for %q in output, got: %q", contains, output)
	return ""
}

func TestLifecycle(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()

	t.Run("create session", func(t *testing.T) {
		result, err := client.Create("test1", CreateOptions{Command: "sh"})
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		if result["name"] != "test1" {
			t.Errorf("name = %v, want test1", result["name"])
		}
	})

	t.Run("send and read", func(t *testing.T) {
		if err := client.Send("test1", "echo hello-world", true); err != nil {
			t.Fatalf("send: %v", err)
		}
		waitForOutput(t, client, "test1", "hello-world")
	})

	t.Run("incremental read tracks position", func(t *testing.T) {
		output1, pos1, err := client.Read("test1", "new", 0, 0)
		if err != nil {
			t.Fatalf("read new: %v", err)
		}
		if pos1 == 0 {
			t.Error("position should be > 0 after reading")
		}

		output2, pos2, err := client.Read("test1", "new", 0, 0)
		if err != nil {
			t.Fatalf("second read: %v", err)
		}
		if pos2 < pos1 {
			t.Errorf("position should not decrease: %d < %d", pos2, pos1)
		}
		if len(output2) >= len(output1) && output1 != "" {
			t.Logf("second read returned more than expected: %q (first was %q)", output2, output1)
		}
	})

	t.Run("list shows session", func(t *testing.T) {
		sessions, err := client.List()
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		found := false
		for _, s := range sessions {
			if s.Name == "test1" {
				found = true
				if s.State != "running" {
					t.Errorf("state = %s, want running", s.State)
				}
			}
		}
		if !found {
			t.Error("session test1 not found in list")
		}
	})

	t.Run("stop preserves output", func(t *testing.T) {
		if err := client.Stop("test1"); err != nil {
			t.Fatalf("stop: %v", err)
		}

		sessions, err := client.List()
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		for _, s := range sessions {
			if s.Name == "test1" && s.State != "stopped" {
				t.Errorf("state after stop = %s, want stopped", s.State)
			}
		}

		output, _, err := client.Read("test1", "all", 0, 0)
		if err != nil {
			t.Fatalf("read after stop: %v", err)
		}
		if !strings.Contains(output, "hello-world") {
			t.Errorf("output after stop should contain hello-world, got: %q", output)
		}
	})

	t.Run("send to stopped session fails", func(t *testing.T) {
		err := client.Send("test1", "should fail", true)
		if err == nil {
			t.Fatal("send to stopped session should fail")
		}
	})

	t.Run("kill removes session", func(t *testing.T) {
		if err := client.Kill("test1"); err != nil {
			t.Fatalf("kill: %v", err)
		}

		sessions, err := client.List()
		if err != nil {
			t.Fatalf("list after kill: %v", err)
		}
		for _, s := range sessions {
			if s.Name == "test1" {
				t.Error("session test1 should not exist after kill")
			}
		}

		_, _, err = client.Read("test1", "all", 0, 0)
		if err == nil {
			t.Error("read after kill should fail")
		}
	})
}

func TestSearchBoundsValidation(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()

	_, err := client.Create("search-test", CreateOptions{Command: "sh"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	defer client.Kill("search-test")

	if err := client.Send("search-test", "echo searchable-text", true); err != nil {
		t.Fatalf("send: %v", err)
	}
	waitForOutput(t, client, "search-test", "searchable-text")

	t.Run("negative before", func(t *testing.T) {
		_, err := client.Search(SearchRequest{
			Name:    "search-test",
			Pattern: "searchable",
			Before:  -1,
		})
		if err == nil {
			t.Fatal("negative before should produce error")
		}
		if !strings.Contains(err.Error(), "non-negative") {
			t.Errorf("error should mention non-negative, got: %v", err)
		}
	})

	t.Run("negative after", func(t *testing.T) {
		_, err := client.Search(SearchRequest{
			Name:    "search-test",
			Pattern: "searchable",
			After:   -5,
		})
		if err == nil {
			t.Fatal("negative after should produce error")
		}
	})

	t.Run("valid search works", func(t *testing.T) {
		result, err := client.Search(SearchRequest{
			Name:    "search-test",
			Pattern: "searchable",
		})
		if err != nil {
			t.Fatalf("search: %v", err)
		}
		if result.TotalMatches == 0 {
			t.Error("expected at least one match")
		}
	})

	t.Run("search with context lines", func(t *testing.T) {
		result, err := client.Search(SearchRequest{
			Name:    "search-test",
			Pattern: "searchable",
			Before:  2,
			After:   2,
		})
		if err != nil {
			t.Fatalf("search: %v", err)
		}
		if result.TotalMatches == 0 {
			t.Error("expected at least one match")
		}
	})

	t.Run("nonexistent session", func(t *testing.T) {
		_, err := client.Search(SearchRequest{
			Name:    "nonexistent",
			Pattern: "test",
		})
		if err == nil {
			t.Fatal("search on nonexistent session should fail")
		}
	})
}

func TestConcurrentAccess(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()

	const numSessions = 5
	var wg sync.WaitGroup

	for i := range numSessions {
		name := "concurrent-" + string(rune('a'+i))
		_, err := client.Create(name, CreateOptions{Command: "sh"})
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		defer client.Kill(name)
	}

	wg.Add(numSessions)
	errors := make(chan error, numSessions*10)

	for i := range numSessions {
		go func(idx int) {
			defer wg.Done()
			name := "concurrent-" + string(rune('a'+idx))

			if err := client.Send(name, "echo output-"+name, true); err != nil {
				errors <- err
				return
			}

			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				output, _, err := client.Read(name, "all", 0, 0)
				if err != nil {
					errors <- err
					return
				}
				if strings.Contains(output, "output-"+name) {
					return
				}
				time.Sleep(50 * time.Millisecond)
			}
			errors <- nil
		}(i)
	}

	wg.Wait()
	close(errors)

	for err := range errors {
		if err != nil {
			t.Errorf("concurrent error: %v", err)
		}
	}

	sessions, err := client.List()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(sessions) != numSessions {
		t.Errorf("expected %d sessions, got %d", numSessions, len(sessions))
	}
}

func TestPerCursorReads(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()

	_, err := client.Create("cursor-test", CreateOptions{Command: "sh"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	defer client.Kill("cursor-test")

	if err := client.Send("cursor-test", "echo first-line", true); err != nil {
		t.Fatalf("send: %v", err)
	}
	waitForOutput(t, client, "cursor-test", "first-line")

	out1, _, err := client.ReadWithCursor("cursor-test", "new", "consumer-a", 0, 0)
	if err != nil {
		t.Fatalf("read cursor-a: %v", err)
	}
	if !strings.Contains(out1, "first-line") {
		t.Errorf("cursor-a first read should contain first-line, got: %q", out1)
	}

	if err := client.Send("cursor-test", "echo second-line", true); err != nil {
		t.Fatalf("send: %v", err)
	}
	waitForOutput(t, client, "cursor-test", "second-line")

	outA, _, err := client.ReadWithCursor("cursor-test", "new", "consumer-a", 0, 0)
	if err != nil {
		t.Fatalf("read cursor-a second: %v", err)
	}
	if !strings.Contains(outA, "second-line") {
		t.Errorf("cursor-a should see second-line, got: %q", outA)
	}
	if strings.Contains(outA, "first-line") {
		t.Errorf("cursor-a should NOT see first-line again, got: %q", outA)
	}

	outB, _, err := client.ReadWithCursor("cursor-test", "new", "consumer-b", 0, 0)
	if err != nil {
		t.Fatalf("read cursor-b: %v", err)
	}
	if !strings.Contains(outB, "first-line") {
		t.Errorf("cursor-b should see first-line (fresh cursor), got: %q", outB)
	}
	if !strings.Contains(outB, "second-line") {
		t.Errorf("cursor-b should see second-line, got: %q", outB)
	}
}

func TestSessionErrorCases(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()

	t.Run("create with invalid name", func(t *testing.T) {
		_, err := client.Create("invalid name!", CreateOptions{Command: "sh"})
		if err == nil {
			t.Fatal("create with invalid name should fail")
		}
	})

	t.Run("duplicate create", func(t *testing.T) {
		_, err := client.Create("dup-test", CreateOptions{Command: "sh"})
		if err != nil {
			t.Fatalf("first create: %v", err)
		}
		defer client.Kill("dup-test")

		_, err = client.Create("dup-test", CreateOptions{Command: "sh"})
		if err == nil {
			t.Fatal("duplicate create should fail")
		}
	})

	t.Run("operations on nonexistent session", func(t *testing.T) {
		if err := client.Send("nope", "test", true); err == nil {
			t.Error("send to nonexistent should fail")
		}
		if _, _, err := client.Read("nope", "all", 0, 0); err == nil {
			t.Error("read nonexistent should fail")
		}
		if err := client.Stop("nope"); err == nil {
			t.Error("stop nonexistent should fail")
		}
		if err := client.Kill("nope"); err == nil {
			t.Error("kill nonexistent should fail")
		}
	})

	t.Run("stop is idempotent", func(t *testing.T) {
		_, err := client.Create("stop-twice", CreateOptions{Command: "sh"})
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		defer client.Kill("stop-twice")

		if err := client.Stop("stop-twice"); err != nil {
			t.Fatalf("first stop: %v", err)
		}
		if err := client.Stop("stop-twice"); err != nil {
			t.Fatalf("second stop should succeed: %v", err)
		}
	})
}

func TestWaitRangeUsesBytePositions(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	if _, err := client.Create("binary", CreateOptions{Command: "sh", Env: []string{"PS1=ready$ "}}); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "binary", "ready$ ")
	if err := client.Send("binary", `printf '\377\n'`, true); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "binary", "\ufffd\r\nready$ ")
	start, err := client.Size("binary")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Send("binary", `echo fresh; printf '\377\n'`, true); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "binary", "\r\nfresh\r\n\ufffd")
	response, err := client.send(Request{Action: "read", Name: "binary", Mode: "from", StartPosition: int64(start)})
	if err != nil {
		t.Fatal(err)
	}
	data, err := extractMapData(response)
	if err != nil || !strings.HasPrefix(data["output"].(string), "echo fresh") || data["start_position"] != float64(start) {
		t.Fatalf("ranged read after invalid UTF-8: response %+v, error %v", response, err)
	}
	ranged, _, err := client.readFrom(context.Background(), "binary", start, false)
	if err != nil || !strings.Contains(ranged.Text, "\xff") {
		t.Fatalf("ranged read lost a byte: %q, %v", ranged.Text, err)
	}
	output, position, err := client.Read("binary", ReadModeNew, 0, 0)
	if err != nil || !strings.Contains(output, "ready$ printf") || position <= start {
		t.Fatalf("ranged read moved the cursor: %q, %d, %v", output, position, err)
	}
	if err := client.Clear("binary"); err != nil {
		t.Fatal(err)
	}
	response, err = client.send(Request{Action: "read", Name: "binary", Mode: "from", StartPosition: int64(position)})
	if err != nil {
		t.Fatal(err)
	}
	data, err = extractMapData(response)
	if err != nil || data["start_position"] != float64(0) || data["position"] != float64(0) {
		t.Fatalf("ranged read after clear: response %+v, error %v", response, err)
	}
}

func TestWaitReadsOutputSinceInput(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	if _, err := client.Create("after-input", CreateOptions{Command: "sh", Env: []string{"PS1=OLD-PROMPT$ "}}); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "after-input", "OLD-PROMPT")
	if err := client.Send("after-input", "echo ready", true); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "after-input", "\r\nready")
	if _, _, err := client.ReadWithCursor("after-input", ReadModeNew, "ahead", 0, 0); err != nil {
		t.Fatal(err)
	}
	for _, cursor := range []string{"", "behind"} {
		options := WaitOptions{WaitPattern: "ready", TimeoutSec: 1}
		if cursor == "behind" {
			options = WaitOptions{SettleMs: 20, TimeoutSec: 1}
		}
		output, _, err := client.WaitRead(context.Background(), "after-input", cursor, options)
		if err != nil || !strings.HasPrefix(output, "echo ready") {
			t.Fatalf("cursor %q: output = %q, error = %v", cursor, output, err)
		}
	}
	output, _, err := client.WaitRead(context.Background(), "after-input", "ahead", WaitOptions{WaitPattern: "ready", TimeoutSec: 1})
	if output != "" || err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("advanced cursor: output = %q, error = %v", output, err)
	}
}

func TestExecWaitForTUIScreen(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	if _, err := client.Create("tui", CreateOptions{Command: "cat", TUIMode: true}); err != nil {
		t.Fatal(err)
	}
	if err := client.Send("tui", "HEADER", true); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "tui", "HEADER")
	result, err := client.Exec(context.Background(), "tui", ExecOptions{Input: "payload", WaitPattern: "(?s)^HEADER.*payload", TimeoutSec: 1})
	if err != nil || !strings.HasPrefix(result.Output, "HEADER") {
		t.Fatalf("TUI wait: result = %+v, error = %v", result, err)
	}
	if _, err := client.Exec(context.Background(), "tui", ExecOptions{Input: "unexpected", WaitPrompt: true}); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("TUI prompt wait: %v", err)
	}
	output, _, err := client.Read("tui", ReadModeAll, 0, 0)
	if err != nil || strings.Contains(output, "unexpected") {
		t.Fatalf("unsupported wait sent input: %q, %v", output, err)
	}
}

func TestExecWaitReturnsWhenSessionExits(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	for _, test := range []struct {
		name, pattern     string
		prompt, wantError bool
	}{
		{name: "settle"},
		{name: "prompt", prompt: true},
		{name: "match", pattern: "\r\nlast"},
		{name: "no-match", pattern: "missing", wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := client.Create(test.name, CreateOptions{Command: "sh", Env: []string{"PS1=ready$ "}}); err != nil {
				t.Fatal(err)
			}
			waitForOutput(t, client, test.name, "ready$ ")
			start := time.Now()
			result, err := client.Exec(context.Background(), test.name, ExecOptions{
				Input: "echo last; exit 7", WaitPattern: test.pattern, WaitPrompt: test.prompt, TimeoutSec: 3,
			})
			if test.wantError {
				if err == nil || !strings.Contains(err.Error(), "session exited before pattern matched") || !strings.Contains(err.Error(), "exit code 7") {
					t.Fatalf("wanted exit error, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if time.Since(start) >= 2*time.Second || !strings.Contains(result.Output, "\r\nlast") {
				t.Fatalf("exit result = %+v, elapsed = %v", result, time.Since(start))
			}
		})
	}
}

func TestWaitPromptLearnsCustomPrompt(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	if _, err := client.Create("custom", CreateOptions{Command: "sh", Env: []string{"PS1=custom-prompt"}}); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "custom", "custom-prompt")
	result, err := client.Exec(context.Background(), "custom", ExecOptions{Input: "echo ready", WaitPrompt: true, TimeoutSec: 2})
	if err != nil || !strings.HasSuffix(result.Output, "custom-prompt") {
		t.Fatalf("prompt exec: result = %+v, error = %v", result, err)
	}
	if _, _, err := client.Read("custom", ReadModeNew, 0, 0); err != nil {
		t.Fatal(err)
	}
	output, _, err := client.WaitRead(context.Background(), "custom", "", WaitOptions{WaitPrompt: true, TimeoutSec: 1})
	if err != nil || output != result.Output {
		t.Fatalf("prompt recheck: output = %q, error = %v", output, err)
	}
}

func TestWaitWithOldDaemonSlicesLocally(t *testing.T) {
	listener, err := net.Listen("unix", filepath.Join(socketTestDir(t), "old.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	oldOutput := "beforeafter"
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			var request Request
			if json.NewDecoder(connection).Decode(&request) == nil {
				response := Response{Success: true}
				switch request.Action {
				case "size":
					response.Data = map[string]int{"size": len(oldOutput)}
				case "send":
					oldOutput += "fresh"
				case "read":
					if request.Mode != readModeFrom {
						response = Response{Error: "expected a ranged read"}
						break
					}
					response.Data = map[string]any{"output": oldOutput, "position": len(oldOutput), "state": "running"}
				default:
					response = Response{Error: "unknown action"}
				}
				json.NewEncoder(connection).Encode(response)
			}
			connection.Close()
		}
	}()
	client := NewClientWithSocketPath(listener.Addr().String())
	result, err := client.Exec(context.Background(), "legacy", ExecOptions{Input: "go", WaitPattern: "fresh", TimeoutSec: 1})
	if err != nil || result.Output != "fresh" || result.Position != len("beforeafterfresh") {
		t.Fatalf("legacy wait: result = %+v, error = %v", result, err)
	}
}

func TestProtocolMismatchRestartMessage(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	connection, err := net.Dial("unix", client.customSocketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if err := json.NewEncoder(connection).Encode(Request{Action: "ping", Version: ProtocolVersion + 1}); err != nil {
		t.Fatal(err)
	}
	var response Response
	if err := json.NewDecoder(connection).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response.Success || !strings.Contains(response.Error, "SIGTERM") || strings.Contains(response.Error, "--stop") {
		t.Fatalf("invalid mismatch message: %+v", response)
	}
}

func TestLooksLikePrompt(t *testing.T) {
	for _, test := range []struct {
		line, learned string
		want          bool
	}{
		{line: "project ❯  ", want: true},
		{line: ">>> ", want: true},
		{line: "custom", learned: "custom", want: true},
		{line: "   ", learned: "   "},
		{line: "Create project demo? [y/N] ", want: true},
		{line: "Continue? ", want: true},
		{line: ">>>"},
		{line: ">>>\t"},
		{line: "ordinary output "},
	} {
		if got := looksLikePrompt(test.line, test.learned); got != test.want {
			t.Errorf("looksLikePrompt(%q, %q) = %t, want %t", test.line, test.learned, got, test.want)
		}
	}
}

func TestWaitPromptIgnoresInvisibleOutput(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	command := "stty -echo; printf 'ready$ '; read -r line; printf '\\033[0m'; sleep 0.6; printf 'ready$ '; exec cat"
	if _, err := client.Create("prompt", CreateOptions{Command: command}); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "prompt", "ready$ ")
	result, err := client.Exec(context.Background(), "prompt", ExecOptions{Input: "go", WaitPrompt: true, TimeoutSec: 2})
	if err != nil || !strings.HasSuffix(result.Output, "ready$ ") {
		t.Fatalf("prompt exec: result = %+v, error = %v", result, err)
	}
}

func TestWaitSettleUsesTimeSinceOutput(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	for _, tui := range []bool{false, true} {
		name := "text"
		if tui {
			name = "tui"
		}
		if _, err := client.Create(name, CreateOptions{Command: "echo READY; exec cat", TUIMode: tui}); err != nil {
			t.Fatal(err)
		}
		waitForOutput(t, client, name, "READY")
	}
	time.Sleep(1300 * time.Millisecond)
	for _, name := range []string{"text", "tui"} {
		started := time.Now()
		output, _, err := client.WaitRead(context.Background(), name, "", WaitOptions{SettleMs: 1100, TimeoutSec: 2})
		if err != nil || !strings.Contains(output, "READY") || time.Since(started) > 500*time.Millisecond {
			t.Errorf("%s settled after %v: output = %q, error = %v", name, time.Since(started), output, err)
		}
	}
}

func TestExecReturnsAtPromptOrSilence(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	if _, err := client.Create("shell", CreateOptions{Command: "sh", Env: []string{"PS1=ready$ "}}); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "shell", "ready$ ")
	exec := func(input string, settleMs int) (string, error) {
		t.Helper()
		result, err := client.Exec(context.Background(), "shell", ExecOptions{Input: input, WaitPrompt: true, SettleMs: settleMs, AllowNoOutput: true, Unread: true})
		if result == nil {
			t.Fatal(err)
		}
		if err := client.MarkRead("shell", "", result.Position); err != nil {
			t.Fatal(err)
		}
		return result.Output, err
	}

	if output, err := exec("sleep 0.6; echo $((40+2))", 5000); err != nil || !strings.Contains(output, "42") {
		t.Fatalf("prompt: %q, %v", output, err)
	}
	if output, _, err := client.Read("shell", ReadModeNew, 0, 0); err != nil || output != "" {
		t.Fatalf("read repeats exec output: %q, %v", output, err)
	}
	if output, err := exec("sleep 1; echo $((50+5))", 400); !errors.Is(err, wait.ErrNoPrompt) || strings.Contains(output, "55") {
		t.Fatalf("silence: %q, %v", output, err)
	}
	if output, _, err := client.WaitRead(context.Background(), "shell", "", WaitOptions{WaitPrompt: true, SettleMs: 5000, TimeoutSec: 5}); err != nil || !strings.Contains(output, "55") || strings.Contains(output, "sleep") {
		t.Fatalf("rest: %q, %v", output, err)
	}

	if _, err := client.Create("screen", CreateOptions{Command: "cat", TUIMode: true}); err != nil {
		t.Fatal(err)
	}
	if result, err := client.Exec(context.Background(), "screen", ExecOptions{Input: "typed", WaitPrompt: true, SettleMs: 200}); err != nil || !strings.Contains(result.Output, "typed") {
		t.Fatalf("full-screen session: %+v, %v", result, err)
	}
}

func TestKeysReturnTheResult(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	if _, err := client.Create("shell", CreateOptions{Command: "sh", Env: []string{"PS1=ready$ "}}); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "shell", "ready$ ")
	send := func(keys ...string) (string, error) {
		t.Helper()
		result, err := client.Exec(context.Background(), "shell", ExecOptions{Keys: keys, WaitPrompt: true, SettleMs: 400, AllowNoOutput: true, Unread: true})
		if result == nil {
			t.Fatal(err)
		}
		if err := client.MarkRead("shell", "", result.Position); err != nil {
			t.Fatal(err)
		}
		return result.Output, err
	}
	if output, err := send("echo $((40+", "2))", "\r"); err != nil || !strings.Contains(output, "echo") || !strings.Contains(output, "42") {
		t.Errorf("writes: %q, %v", output, err)
	}

	// A key without output ends after the silence, not at the timeout.
	if _, err := send("stty -echo\r"); err != nil {
		t.Error(err)
	}
	began := time.Now()
	if output, err := send("x"); output != "" || !errors.Is(err, wait.ErrNoPrompt) || time.Since(began) > 3*time.Second {
		t.Errorf("silent key: %q, %v after %s", output, err, time.Since(began))
	}
}

func TestFullScreenKeysMatchTerminal(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	if _, err := client.Create("keys", CreateOptions{Command: `sh -c "stty raw -echo; printf '\033[?1hgo'; dd bs=1 count=4 2>/dev/null | od -An -tx1; sleep 5"`, TUIMode: true}); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "keys", "go")
	if err := client.Send("keys", "\x1b[B", false); err != nil {
		t.Fatal(err)
	}
	result, err := client.Exec(context.Background(), "keys", ExecOptions{Input: "", WaitPattern: "1b.*4f.*42.*0d", TimeoutSec: 3})
	if err != nil {
		t.Fatalf("down arrow and Enter: %+v, %v", result, err)
	}
}

func TestUnreadOutputIsReturnedOnce(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	ctx := context.Background()
	if _, err := client.Create("shell", CreateOptions{Command: "sh", Env: []string{"PS1=ready$ "}}); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "shell", "ready$ ")
	exec := func(input string) *ExecResult {
		t.Helper()
		result, err := client.Exec(ctx, "shell", ExecOptions{Input: input, WaitPrompt: true, SettleMs: 3000, Unread: true})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := exec("(sleep 0.4; echo back$((1+1))ground) &")
	if err := client.MarkRead("shell", "", first.Position); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "shell", "back2ground")
	second := exec("echo next")
	if !strings.HasPrefix(second.Output, "back2ground") || !strings.Contains(second.Output, "\nnext") {
		t.Errorf("exec hides or repeats older output: %q", second.Output)
	}

	// Nothing counts as read before MarkRead, as after a cancelled call.
	if output, _, err := client.Unread(ctx, "shell", ""); err != nil || output != second.Output {
		t.Errorf("unread: %q, %v", output, err)
	}
	if err := client.MarkRead("shell", "", second.Position); err != nil {
		t.Fatal(err)
	}
	if output, _, err := client.Unread(ctx, "shell", ""); err != nil || output != "" {
		t.Errorf("repeated: %q, %v", output, err)
	}
	output, _, err := client.WaitRead(ctx, "shell", "other", WaitOptions{WaitPattern: "next", TimeoutSec: 1, Unread: true})
	if err != nil || !strings.Contains(output, "back2ground") || !strings.Contains(output, "next") {
		t.Errorf("other cursor: %q, %v", output, err)
	}
}

func TestFullMemoryBufferKeepsPositions(t *testing.T) {
	client, cleanup := setupTestServerWithStorage(t, NewMemoryStorage(64))
	defer cleanup()
	ctx := context.Background()
	if _, err := client.Create("shell", CreateOptions{Command: "sh", Env: []string{"PS1=$ "}}); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{"echo $((111111111*9)) filling the buffer up", "echo $((222222222*3)) filling the buffer up"} {
		result, err := client.Exec(ctx, "shell", ExecOptions{Input: input, WaitPrompt: true, SettleMs: 2000, Unread: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := client.MarkRead("shell", "", result.Position); err != nil {
			t.Fatal(err)
		}
	}
	result, err := client.Exec(ctx, "shell", ExecOptions{Input: "echo $((40+2))", WaitPattern: "42", TimeoutSec: 2, Unread: true})
	if err != nil || !strings.Contains(result.Output, "42") || strings.Contains(result.Output, "filling") {
		t.Fatalf("%+v, %v", result, err)
	}
	info, err := client.Info("shell")
	if err != nil || info.BytesBuffered > 64 {
		t.Errorf("info: %+v, %v", info, err)
	}
	if err := client.Clear("shell"); err != nil {
		t.Fatal(err)
	}
	if result, err := client.Exec(ctx, "shell", ExecOptions{Input: "echo $((50+5))", WaitPattern: "55", TimeoutSec: 2, Unread: true}); err != nil {
		t.Errorf("after clear: %+v, %v", result, err)
	}
}

func TestInvalidPatternSendsNothing(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	if _, err := client.Create("cat", CreateOptions{Command: "cat"}); err != nil {
		t.Fatal(err)
	}
	if result, err := client.Exec(context.Background(), "cat", ExecOptions{Input: "typed", WaitPattern: "[", Unread: true}); result != nil || err == nil {
		t.Errorf("%+v, %v", result, err)
	}
	time.Sleep(100 * time.Millisecond)
	if output, _, err := client.Read("cat", ReadModeAll, 0, 0); err != nil || output != "" {
		t.Errorf("input was sent: %q, %v", output, err)
	}
}
