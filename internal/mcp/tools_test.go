package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestInvalidArguments(t *testing.T) {
	registry := NewToolRegistry()
	for _, test := range []struct{ tool, args, want string }{
		{"create", `{"name":"s","wait_pattern":"("}`, "invalid pattern"},
		{"exec", `{"name":"s","input":"x","wait_prompt":true}`, "wait_prompt"},
		{"exec", `{"name":"s","input":"x","settle_ms":0}`, "settle_ms must be"},
		{"exec", `{"name":"s","input":"x","max_output_bytes":0}`, "max_output_bytes"},
		{"exec", `{"name":"s","input":"x","max_output_bytes":1.5}`, "max_output_bytes"},
		{"send", `{"name":"s","inputs":[]}`, "inputs is required"},
		{"send", `{"name":"s","inputs":["ok","\\xZZ"]}`, "escape"},
		{"read", `{"name":"s","max_output_bytes":-1}`, "max_output_bytes"},
		{"read", `{"name":"s","tail":1,"search":"x"}`, "only one of"},
		{"read", `{"name":"s","tail":-1}`, "must not be negative"},
		{"read", `{"name":"s","search":"x","settle_ms":100}`, "do not wait"},
		{"manage", `{"name":"s","action":"delete"}`, "action must be"},
		{"manage", `{"name":"s","action":"resize"}`, "resize needs"},
		{"manage", `{"name":"s","action":"kill","cols":80}`, "only with action resize"},
	} {
		_, err := registry.handler(test.tool)(context.Background(), json.RawMessage(test.args))
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s %s: got %v, want %q", test.tool, test.args, err, test.want)
		}
	}
}

// Agents pay for the definitions in every conversation.
func TestToolDefinitionsStaySmall(t *testing.T) {
	data, err := json.Marshal(NewToolRegistry().List())
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > 5000 {
		t.Errorf("tool definitions take %d bytes, limit 5000", len(data))
	}
}
