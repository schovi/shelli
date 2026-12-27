package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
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
	tools.register("read", "", nil, func(_ json.RawMessage) (*CallToolResult, error) {
		close(started)
		<-release
		order <- "read"
		return &CallToolResult{}, nil
	})
	tools.register("send", "", nil, func(_ json.RawMessage) (*CallToolResult, error) {
		order <- "send"
		return &CallToolResult{}, nil
	})
	for _, name := range []string{"info", "list"} {
		tools.register(name, "", nil, func(_ json.RawMessage) (*CallToolResult, error) {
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
	release := make(chan struct{})
	started := make(chan struct{})
	ran := make(chan string, 3)
	tools := &ToolRegistry{}
	tools.register("read", "", nil, func(_ json.RawMessage) (*CallToolResult, error) {
		close(started)
		<-release
		return &CallToolResult{}, nil
	})
	for _, name := range []string{"exec", "send"} {
		tools.register(name, "", nil, func(_ json.RawMessage) (*CallToolResult, error) {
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
	close(release)
	_ = writer.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(ran) != 1 || <-ran != "send" || len(output) != 0 {
		t.Fatal("cancelled calls must neither run later nor reply")
	}
}

type responseLines chan string

func (lines responseLines) Write(data []byte) (int, error) {
	lines <- string(data)
	return len(data), nil
}
