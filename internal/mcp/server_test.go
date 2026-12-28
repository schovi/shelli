package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/schovi/shelli/internal/daemon"
)

func TestStdioProtocol(t *testing.T) {
	input := strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/unknown"}
{"jsonrpc":"2.0","method":"ping"}
{"jsonrpc":"2.0","method":42}
{"jsonrpc":"2.0","id":9007199254740993,"method":"ping"}
{"jsonrpc":"2.0","id":"discover","method":"server/discover"}
{"jsonrpc":"2.0","id":"unknown","method":"tools/call","params":{"name":"unknown"}}`)
	var output bytes.Buffer
	server := &Server{reader: bufio.NewReader(input), writer: &output, tools: &ToolRegistry{}}
	if err := server.Run(); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("want 3 responses, got %q", output.String())
	}
	for index, expected := range []struct {
		id   string
		code int
	}{{"9007199254740993", 0}, {`"discover"`, -32601}, {`"unknown"`, -32602}} {
		var response struct {
			ID    json.RawMessage
			Error Error
		}
		if err := json.Unmarshal([]byte(lines[index]), &response); err != nil {
			t.Fatal(err)
		}
		if string(response.ID) != expected.id || response.Error.Code != expected.code {
			t.Errorf("unexpected response: %s", lines[index])
		}
	}
}

func TestInitializeNegotiation(t *testing.T) {
	for requested, expected := range map[string]string{
		"2024-11-05": "2024-11-05",
		"2025-03-26": "2025-11-25",
		"2025-06-18": "2025-06-18",
		"2025-11-25": "2025-11-25",
		"2026-07-28": "2025-11-25",
	} {
		var output bytes.Buffer
		input := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + requested + `"}}` + "\n"
		server := &Server{reader: bufio.NewReader(strings.NewReader(input)), writer: &output}
		if err := server.Run(); err != nil {
			t.Fatal(err)
		}
		var response struct{ Result InitializeResult }
		if err := json.Unmarshal(output.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response.Result.ProtocolVersion != expected {
			t.Errorf("requested %s, got %s, want %s", requested, response.Result.ProtocolVersion, expected)
		}
	}
}

func TestStdioToolOrdering(t *testing.T) {
	input, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	started := make(chan struct{})
	order := make(chan string, 2)
	tools := &ToolRegistry{}
	tools.register("read", "", nil, func(_ context.Context, _ json.RawMessage) (*CallToolResult, error) {
		close(started)
		<-release
		order <- "read"
		return &CallToolResult{}, nil
	})
	tools.register("send", "", nil, func(_ context.Context, _ json.RawMessage) (*CallToolResult, error) {
		order <- "send"
		return &CallToolResult{}, nil
	})
	for _, name := range []string{"info", "list"} {
		tools.register(name, "", nil, func(_ context.Context, _ json.RawMessage) (*CallToolResult, error) {
			return &CallToolResult{}, nil
		})
	}
	output := make(responseLines, 10)
	server := &Server{reader: bufio.NewReader(input), writer: output, tools: tools}
	done := make(chan error, 1)
	go func() { done <- server.Run() }()
	go func() {
		_, _ = io.WriteString(writer, `{"jsonrpc":"2.0","id":"slow","method":"tools/call","params":{"name":"read","arguments":{"name":"one"}}}
{"jsonrpc":"2.0","id":"send","method":"tools/call","params":{"name":"send","arguments":{"name":"one"}}}
{"jsonrpc":"2.0","id":"info","method":"tools/call","params":{"name":"info","arguments":{"name":"two"}}}
{"jsonrpc":"2.0","id":"list","method":"tools/call","params":{"name":"list","arguments":{"name":"one"}}}
{"jsonrpc":"2.0","id":"ping","method":"ping"}`)
		_ = writer.Close()
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("read did not start")
	}
	seen := map[string]bool{}
	for range 3 {
		select {
		case line := <-output:
			var response struct{ ID string }
			if err := json.Unmarshal([]byte(line), &response); err != nil {
				t.Fatal(err)
			}
			seen[response.ID] = true
		case <-time.After(time.Second):
			t.Fatal("independent request stalled")
		}
	}
	if !seen["info"] || !seen["list"] || !seen["ping"] || len(order) != 0 {
		t.Fatalf("responses during blocked read: %v, queued order events: %d", seen, len(order))
	}
	release <- struct{}{}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("server did not drain")
	}
	if len(order) != 2 || <-order != "read" || <-order != "send" {
		t.Fatal("same-session tools ran out of order")
	}
	if len(output) != 2 || !strings.Contains(<-output, `"id":"slow"`) || !strings.Contains(<-output, `"id":"send"`) {
		t.Fatal("expected the read response, then the send response")
	}
}

func TestStdioCancellation(t *testing.T) {
	input, writer := io.Pipe()
	started := make(chan struct{})
	ran := make(chan string, 3)
	tools := &ToolRegistry{}
	tools.register("read", "", nil, func(ctx context.Context, _ json.RawMessage) (*CallToolResult, error) {
		close(started)
		<-ctx.Done()
		return &CallToolResult{}, nil
	})
	for _, name := range []string{"exec", "send"} {
		tools.register(name, "", nil, func(_ context.Context, _ json.RawMessage) (*CallToolResult, error) {
			ran <- name
			return &CallToolResult{}, nil
		})
	}
	output := make(responseLines, 10)
	server := &Server{reader: bufio.NewReader(input), writer: output, tools: tools}
	done := make(chan error, 1)
	go func() { done <- server.Run() }()

	_, _ = io.WriteString(writer, `{"jsonrpc":"2.0","id":"slow","method":"tools/call","params":{"name":"read","arguments":{"name":"one"}}}`+"\n")
	<-started
	_, _ = io.WriteString(writer, `{"jsonrpc":"2.0","id":"queued","method":"tools/call","params":{"name":"exec","arguments":{"name":"one"}}}
{"jsonrpc":"2.0","id":"interrupt","method":"tools/call","params":{"name":"send","arguments":{"name":"one"}}}
{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"queued"}}
{"jsonrpc":"2.0","id":"ping","method":"ping"}
`)
	if line := <-output; !strings.Contains(line, `"id":"ping"`) || len(ran) != 0 {
		t.Fatalf("a queued call ran before the read ended: %s", line)
	}
	_, _ = io.WriteString(writer, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"sl\u006fw"}}`+"\n")
	select {
	case line := <-output:
		if !strings.Contains(line, `"id":"interrupt"`) {
			t.Fatalf("unexpected response: %s", line)
		}
	case <-time.After(time.Second):
		t.Fatal("the cancelled read still blocks its session")
	}
	_ = writer.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(ran) != 1 || <-ran != "send" || len(output) != 0 {
		t.Fatal("cancelled calls must neither run later nor reply")
	}
}

func TestCancelledReadPreservesFutureOutput(t *testing.T) {
	client := startDaemon(t)
	if _, err := client.Create("one", daemon.CreateOptions{Command: "cat"}); err != nil {
		t.Fatal(err)
	}

	tools := &ToolRegistry{client: client}
	started := make(chan struct{})
	readDone := make(chan struct{})
	tools.register("wait", "", nil, func(ctx context.Context, args json.RawMessage) (*CallToolResult, error) {
		close(started)
		defer close(readDone)
		return tools.callRead(ctx, args)
	})
	tools.register("send", "", nil, func(ctx context.Context, args json.RawMessage) (*CallToolResult, error) {
		result, err := tools.callSend(ctx, args)
		select {
		case <-readDone:
		case <-time.After(time.Second):
			return nil, fmt.Errorf("cancelled read did not return")
		}
		return result, err
	})
	input, writer := io.Pipe()
	defer writer.Close()
	output := make(responseLines, 10)
	server := &Server{reader: bufio.NewReader(input), writer: output, tools: tools}
	done := make(chan error, 1)
	go func() { done <- server.Run() }()

	_, _ = io.WriteString(writer, `{"jsonrpc":"2.0","id":"wait","method":"tools/call","params":{"name":"wait","arguments":{"name":"one","wait_pattern":"TOKEN","timeout_sec":2}}}`+"\n")
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("pattern read did not start")
	}
	_, _ = io.WriteString(writer, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"wait"}}
{"jsonrpc":"2.0","id":"send","method":"tools/call","params":{"name":"send","arguments":{"name":"one","inputs":["TOKEN\n"]}}}
`)
	select {
	case line := <-output:
		if !strings.Contains(line, `"id":"send"`) || !strings.Contains(line, "TOKEN") {
			t.Fatalf("unexpected send response: %s", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("send after cancellation did not return")
	}
	_ = writer.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(output) != 0 {
		t.Fatalf("cancelled read answered: %s", <-output)
	}
}

func TestStdioCancelsCallsAtDrainLimit(t *testing.T) {
	tools := &ToolRegistry{}
	cancelled := make(chan error, 1)
	tools.register("read", "", nil, func(ctx context.Context, _ json.RawMessage) (*CallToolResult, error) {
		<-ctx.Done()
		cancelled <- ctx.Err()
		return &CallToolResult{}, nil
	})
	input := strings.NewReader(`{"jsonrpc":"2.0","id":"read","method":"tools/call","params":{"name":"read","arguments":{"name":"one"}}}`)
	output := make(responseLines, 1)
	server := &Server{reader: bufio.NewReader(input), writer: output, tools: tools}
	if err := server.Run(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-cancelled:
		if err != context.Canceled {
			t.Fatalf("read returned %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("stdin drain limit did not cancel the running read")
	}
	if len(output) != 0 {
		t.Fatal("cancelled read replied")
	}
}

func startDaemon(t *testing.T) *daemon.Client {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "shelli-mcp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	background, err := daemon.NewServer(daemon.WithSocketDir(dir))
	if err != nil {
		t.Fatal(err)
	}
	listening := make(chan error, 1)
	go func() { listening <- background.Start() }()
	t.Cleanup(func() {
		background.Shutdown()
		if err := <-listening; err != nil {
			t.Error(err)
		}
	})
	client := daemon.NewClientWithSocketPath(dir + "/shelli.sock")
	for deadline := time.Now().Add(time.Second); !client.Ping(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("daemon did not start")
		}
	}
	return client
}

func resultText(result *CallToolResult) string {
	var text strings.Builder
	for _, block := range result.Content {
		text.WriteString(block.Text + "\n")
	}
	return text.String()
}

func TestCreateReturnsFirstOutput(t *testing.T) {
	tools := &ToolRegistry{client: startDaemon(t)}
	for _, test := range []struct{ args, want string }{
		{`{"name":"prompt","command":"sh -c 'printf \"ready> \"; cat'"}`, "ready>"},
		{`{"name":"screen","command":"sh -c 'sleep 1; printf me; printf nu; cat'","tui":true}`, "menu"},
		{`{"name":"server","command":"sh -c 'echo building; sleep 1; echo rea\"\"dy; cat'","wait_pattern":"ready"}`, "ready"},
		{`{"name":"ended","command":"sh -c 'echo broken; exit 3'"}`, "exit code 3"},
	} {
		result, err := tools.callCreate(context.Background(), json.RawMessage(test.args))
		if err != nil || !strings.Contains(resultText(result), test.want) {
			t.Errorf("%s: got %+v, %v, want %q", test.args, result, err, test.want)
			continue
		}
		result.delivered()
	}
	result, err := tools.callRead(context.Background(), json.RawMessage(`{"name":"prompt"}`))
	if err != nil || strings.Contains(resultText(result), "ready>") {
		t.Errorf("read repeated the first output: %+v, %v", result, err)
	}
}

type responseLines chan string

func (lines responseLines) Write(data []byte) (int, error) {
	lines <- string(data)
	return len(data), nil
}

func TestCancelledCallKeepsOutputUnread(t *testing.T) {
	tools := &ToolRegistry{}
	input, writer := io.Pipe()
	defer writer.Close()
	started := make(chan struct{})
	delivered := make(chan string, 2)
	result := func(name string) *CallToolResult {
		return &CallToolResult{delivered: func() { delivered <- name }}
	}
	tools.register("slow", "", nil, func(ctx context.Context, _ json.RawMessage) (*CallToolResult, error) {
		close(started)
		<-ctx.Done()
		return result("slow"), nil
	})
	tools.register("fast", "", nil, func(context.Context, json.RawMessage) (*CallToolResult, error) {
		return result("fast"), nil
	})
	output := make(responseLines, 2)
	server := &Server{reader: bufio.NewReader(input), writer: output, tools: tools}
	done := make(chan error, 1)
	go func() { done <- server.Run() }()
	_, _ = io.WriteString(writer, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"slow","arguments":{"name":"one"}}}`+"\n")
	<-started
	_, _ = io.WriteString(writer, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"fast","arguments":{"name":"one"}}}
`)
	_ = writer.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(delivered) != 1 || <-delivered != "fast" || len(output) != 1 {
		t.Fatal("a cancelled call consumed output or answered")
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestLostResponseKeepsOutputUnread(t *testing.T) {
	tools := &ToolRegistry{}
	tools.register("read", "", nil, func(context.Context, json.RawMessage) (*CallToolResult, error) {
		return &CallToolResult{delivered: func() { t.Error("a lost response consumed output") }}, nil
	})
	input := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read","arguments":{"name":"one"}}}` + "\n")
	server := &Server{reader: bufio.NewReader(input), writer: brokenWriter{}, tools: tools}
	if err := server.Run(); err != nil {
		t.Fatal(err)
	}
}

func TestSlowDeliveryDoesNotBlockOtherCalls(t *testing.T) {
	tools := &ToolRegistry{}
	delivering, release := make(chan struct{}), make(chan struct{})
	tools.register("slow", "", nil, func(context.Context, json.RawMessage) (*CallToolResult, error) {
		return &CallToolResult{delivered: func() { close(delivering); <-release }}, nil
	})
	input, writer := io.Pipe()
	output := make(responseLines, 2)
	server := &Server{reader: bufio.NewReader(input), writer: output, tools: tools}
	done := make(chan error, 1)
	go func() { done <- server.Run() }()
	_, _ = io.WriteString(writer, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"slow","arguments":{"name":"one"}}}`+"\n")
	<-delivering
	<-output
	go func() { _, _ = io.WriteString(writer, `{"jsonrpc":"2.0","id":2,"method":"ping"}`+"\n") }()
	select {
	case <-output:
	case <-time.After(2 * time.Second):
		t.Error("ping waits for another session's delivery")
	}
	close(release)
	_ = writer.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
