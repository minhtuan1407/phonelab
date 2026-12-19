package main

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const initializeRequest = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{"resources":{},"prompts":{}},"clientInfo":{"name":"zeroclaw","version":"0.9.0"}}}`
const initializedNotice = `{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`

// Probe the installed client's wire format, including the silent notification.
// Discovery must also work without contacting Telnyx or configuring a credential.
func TestBinaryStdioDiscovery(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "telnyx-memory")
	build := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-o", bin, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("MCP executable unavailable: %s", output)
	}
	cmd := exec.Command(bin)
	cmd.Stdin = strings.NewReader(strings.Join([]string{
		initializeRequest, initializedNotice,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/list","params":{}}`,
		`{"jsonrpc":"2.0","id":"ping","method":"ping"}`,
	}, "\n") + "\n")
	output, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(output), []byte("\n"))
	if len(lines) != 4 {
		t.Fatalf("wanted four JSON-RPC response lines, got %d", len(lines))
	}
	type discoveryReply struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  struct {
			ProtocolVersion string                     `json:"protocolVersion"`
			Capabilities    map[string]json.RawMessage `json:"capabilities"`
			Tools           []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				InputSchema struct {
					Type                 string
					AdditionalProperties *bool
					OneOf, AnyOf, AllOf  json.RawMessage
					Required             []string
					Properties           map[string]struct{ Description string }
				} `json:"inputSchema"`
			} `json:"tools"`
			Resources []struct{ URI string } `json:"resources"`
		} `json:"result"`
	}
	got := make([]discoveryReply, len(lines))
	for i, line := range lines {
		if err := json.Unmarshal(line, &got[i]); err != nil {
			t.Fatalf("invalid response: %v", err)
		}
	}
	if got[0].JSONRPC != "2.0" || string(got[0].ID) != "1" || got[0].Result.ProtocolVersion != "2024-11-05" ||
		got[0].Result.Capabilities["tools"] == nil || got[0].Result.Capabilities["resources"] == nil {
		t.Fatal("missing ZeroClaw protocol or capabilities")
	}
	names := map[string]bool{}
	alternatives := map[string][2]string{
		"remember": {"text", "operation_id"},
		"forget":   {"source_id", "memory_id"},
	}
	for _, tool := range got[1].Result.Tools {
		if tool.InputSchema.Type != "object" || tool.InputSchema.AdditionalProperties == nil || *tool.InputSchema.AdditionalProperties {
			t.Fatalf("unbounded argument schema for %s", tool.Name)
		}
		if options, ok := alternatives[tool.Name]; ok {
			schema := tool.InputSchema
			// ZeroClaw drops the root type from a composed OpenAI tool schema.
			// GLM needs a plain object. The server checks exclusivity on call.
			if schema.OneOf != nil || schema.AnyOf != nil || schema.AllOf != nil || len(schema.Required) != 0 {
				t.Fatalf("%s needs plain, independently optional fields for GLM", tool.Name)
			}
			if !strings.Contains(tool.Description, "exactly one") {
				t.Fatalf("%s must explain how many fields to supply", tool.Name)
			}
			for i, option := range options {
				if !strings.Contains(tool.Description, option) || !strings.Contains(schema.Properties[option].Description, options[1-i]) {
					t.Fatalf("%s must describe the alternative to %s", tool.Name, option)
				}
			}
		}
		if tool.Name == "remember" && (!strings.Contains(tool.InputSchema.Properties["source_id"].Description, "operation_id") ||
			!strings.Contains(tool.Description, "stored") || strings.Contains(tool.Description, "Only completed confirms storage")) {
			t.Fatal("remember must distinguish processing from extracted facts and explain source receipt checks")
		}
		names[tool.Name] = true
	}
	if len(names) != 4 || !names["remember"] || !names["recall"] || !names["list"] || !names["forget"] {
		t.Fatalf("unexpected tools: %v", names)
	}
	if string(got[1].ID) != "2" || string(got[2].ID) != "3" || len(got[2].Result.Resources) != 1 ||
		got[2].Result.Resources[0].URI != "telnyx-memory://owner/summary" || string(got[3].ID) != `"ping"` {
		t.Fatal("wrong resource or response id")
	}
}
