// telnyx-memory serves one owner's memory to the local ZeroClaw stdio client.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"

	"homelab/ufi-router/internal/telnyxkey"
)

const summaryURI = "telnyx-memory://owner/summary"
const maxRequestBytes = 32 * 1024

type object = map[string]any

func main() {
	s := newMemoryServer(func() string { return telnyxkey.Read("/etc/zeroclaw/telnyx.env") }, nil)
	if err := s.serve(os.Stdin, os.Stdout); err != nil {
		os.Exit(1)
	}
}

type rpcRequest struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func rpcError(id json.RawMessage, code int, message string) object {
	return object{"jsonrpc": "2.0", "id": id, "error": object{"code": code, "message": message}}
}

// ZeroClaw 0.9.0 uses one JSON-RPC message per line. Drain oversized frames so
// a bad request neither consumes unbounded RAM nor desynchronizes later calls.
func (s *memoryServer) serve(in io.Reader, out io.Writer) error {
	reader := bufio.NewReaderSize(in, maxRequestBytes+1)
	writer := json.NewEncoder(out)
	initialized := false
	for {
		line, err := reader.ReadSlice('\n')
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = reader.ReadSlice('\n')
			}
			if writeErr := writer.Encode(rpcError(nil, -32600, "Request exceeds size limit.")); writeErr != nil {
				return writeErr
			}
		case len(bytes.TrimSpace(line)) != 0:
			reply := s.dispatch(line, &initialized)
			if reply != nil {
				if writeErr := writer.Encode(reply); writeErr != nil {
					return writeErr
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (s *memoryServer) dispatch(line []byte, initialized *bool) object {
	var req rpcRequest
	if !json.Valid(line) {
		return rpcError(nil, -32700, "Invalid JSON.")
	}
	if json.Unmarshal(line, &req) != nil || req.Version != "2.0" || req.Method == "" {
		return rpcError(nil, -32600, "Invalid JSON-RPC request.")
	}
	// Notifications never trigger a tool or receive a reply.
	if req.ID == nil {
		return nil
	}
	lead := req.ID[0]
	if len(req.ID) > 130 || !(lead == '"' || lead == '-' || (lead >= '0' && lead <= '9')) {
		return rpcError(nil, -32600, "Invalid request id.")
	}
	if !*initialized && req.Method != "initialize" && req.Method != "ping" {
		return rpcError(req.ID, -32002, "Initialize the MCP session first.")
	}
	var result any
	switch req.Method {
	case "initialize":
		*initialized = true
		result = object{
			"protocolVersion": "2024-11-05",
			"capabilities":    object{"tools": object{}, "resources": object{}},
			"serverInfo":      object{"name": "telnyx-memory", "version": "1.0.0"},
		}
	case "ping":
		result = object{}
	case "tools/list":
		result = object{"tools": toolDefinitions}
	case "tools/call":
		var p struct {
			Name      string
			Arguments json.RawMessage
		}
		if json.Unmarshal(req.Params, &p) != nil || p.Name == "" {
			return rpcError(req.ID, -32602, "Expected a tool name and arguments.")
		}
		ctx, cancel := context.WithTimeout(context.Background(), toolTimeout)
		defer cancel()
		data, err := s.call(ctx, p.Name, p.Arguments)
		if errors.Is(err, errUnknownTool) {
			return rpcError(req.ID, -32602, "Unknown tool.")
		}
		var text string
		if err != nil {
			text = err.Error()
		} else {
			b, marshalErr := json.Marshal(data)
			if marshalErr != nil {
				return rpcError(req.ID, -32603, "Unable to encode result.")
			}
			text = string(b)
		}
		result = object{"content": []object{{"type": "text", "text": text}}, "isError": err != nil}
	case "resources/list":
		result = object{"resources": []object{{"uri": summaryURI, "name": "Owner memory summary", "mimeType": "text/plain",
			"description": "A bounded, untrusted summary of owner facts for session startup."}}}
	case "resources/read":
		var p struct{ URI string }
		if json.Unmarshal(req.Params, &p) != nil || p.URI != summaryURI {
			return rpcError(req.ID, -32602, "Unknown resource URI.")
		}
		result = object{"contents": []object{{"uri": summaryURI, "mimeType": "text/plain", "text": s.summary()}}}
	default:
		return rpcError(req.ID, -32601, "Unknown method.")
	}
	return object{"jsonrpc": "2.0", "id": req.ID, "result": result}
}
