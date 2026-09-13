package webserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/seriald"
)

const (
	mcpModernVersion = "2026-07-28"
	mcpLegacyVersion = "2025-11-25"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type toolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	var req rpcRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	if err := dec.Decode(&req); err != nil {
		s.writeRPC(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}})
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		s.writeRPC(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32600, Message: "invalid request"}})
		return
	}

	modern := r.Header.Get("MCP-Protocol-Version") != ""
	if modern {
		requestedVersion := r.Header.Get("MCP-Protocol-Version")
		if requestedVersion != mcpModernVersion {
			s.writeRPC(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32022, Message: "unsupported protocol version", Data: map[string]any{"supported": []string{mcpModernVersion}, "requested": requestedVersion}}})
			return
		}
		if rpcErr := validateModernRequestMeta(req.Params, requestedVersion); rpcErr != nil {
			s.writeRPC(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: rpcErr})
			return
		}
		if got := r.Header.Get("Mcp-Method"); got == "" || got != req.Method {
			s.writeRPC(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32020, Message: "Mcp-Method header mismatch"}})
			return
		}
		if req.Method == "tools/call" {
			var p struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if p.Name == "" || r.Header.Get("Mcp-Name") != p.Name {
				s.writeRPC(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32020, Message: "Mcp-Name header mismatch"}})
				return
			}
		}
	}

	if len(req.ID) == 0 || string(req.ID) == "null" {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	result, rpcErr := s.dispatchMCP(r.Context(), req, modern)
	if modern && rpcErr == nil {
		result = stampModernResult(result)
	}
	status := http.StatusOK
	if rpcErr != nil && modern && rpcErr.Code >= -32022 && rpcErr.Code <= -32020 {
		status = http.StatusBadRequest
	}
	s.writeRPC(w, status, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rpcErr})
}

func validateModernRequestMeta(params json.RawMessage, headerVersion string) *rpcError {
	var envelope struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if len(params) == 0 || json.Unmarshal(params, &envelope) != nil || envelope.Meta == nil {
		return &rpcError{Code: -32602, Message: "modern MCP requests require params._meta"}
	}

	var bodyVersion string
	versionRaw, ok := envelope.Meta["io.modelcontextprotocol/protocolVersion"]
	if !ok || json.Unmarshal(versionRaw, &bodyVersion) != nil || bodyVersion == "" {
		return &rpcError{Code: -32020, Message: "MCP-Protocol-Version header does not match request _meta"}
	}
	if bodyVersion != headerVersion {
		return &rpcError{Code: -32020, Message: "MCP-Protocol-Version header does not match request _meta"}
	}
	if bodyVersion != mcpModernVersion {
		return &rpcError{Code: -32022, Message: "unsupported protocol version", Data: map[string]any{"supported": []string{mcpModernVersion}, "requested": bodyVersion}}
	}

	capsRaw, ok := envelope.Meta["io.modelcontextprotocol/clientCapabilities"]
	if !ok {
		return &rpcError{Code: -32602, Message: "request _meta is missing clientCapabilities"}
	}
	var caps map[string]any
	if json.Unmarshal(capsRaw, &caps) != nil || caps == nil {
		return &rpcError{Code: -32602, Message: "request clientCapabilities must be an object"}
	}
	return nil
}

func stampModernResult(result any) any {
	m, ok := result.(map[string]any)
	if !ok {
		return result
	}

	meta, _ := m["_meta"].(map[string]any)
	if meta == nil {
		meta = make(map[string]any)
	}
	meta["io.modelcontextprotocol/serverInfo"] = map[string]string{
		"name":    "en7523ctl",
		"version": "1",
	}
	m["_meta"] = meta
	return m
}

func (s *Server) writeRPC(w http.ResponseWriter, status int, response rpcResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(response)
}

func (s *Server) dispatchMCP(ctx context.Context, req rpcRequest, modern bool) (any, *rpcError) {
	switch req.Method {
	case "server/discover":
		if !modern {
			return nil, &rpcError{Code: -32601, Message: "method not found"}
		}
		return map[string]any{
			"resultType":        "complete",
			"supportedVersions": []string{mcpModernVersion},
			"capabilities":      map[string]any{"tools": map[string]any{}},
			"instructions":      "Use serial_list_ports first. For incremental UART reads, preserve the cursor returned by serial_read/serial_write_and_read. Cursors are monotonic byte offsets for the daemon lifetime.",
			"ttlMs":             30000,
			"cacheScope":        "private",
		}, nil
	case "initialize":
		if modern {
			return nil, &rpcError{Code: -32601, Message: "initialize is not used by MCP 2026-07-28"}
		}
		return map[string]any{
			"protocolVersion": mcpLegacyVersion,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]string{"name": "en7523ctl", "version": "1"},
			"instructions":    "Use serial_list_ports first, then serial_read/serial_write_and_read with cursors for deterministic UART interaction.",
		}, nil
	case "ping":
		if modern {
			return nil, &rpcError{Code: -32601, Message: "method not found"}
		}
		return map[string]any{}, nil
	case "tools/list":
		result := map[string]any{"tools": s.mcpTools()}
		if modern {
			result["resultType"] = "complete"
			result["ttlMs"] = 30000
			result["cacheScope"] = "private"
		}
		return result, nil
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || p.Name == "" {
			return nil, &rpcError{Code: -32602, Message: "invalid tool call parameters"}
		}
		text, structured, isErr := s.callMCPTool(ctx, p.Name, p.Arguments)
		result := map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": isErr,
		}
		if structured != nil {
			result["structuredContent"] = structured
		}
		if modern {
			result["resultType"] = "complete"
		}
		return result, nil
	default:
		return nil, &rpcError{Code: -32601, Message: "method not found"}
	}
}

func objectSchema(properties map[string]any, required ...string) map[string]any {
	m := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}

func (s *Server) mcpTools() []toolDefinition {
	return []toolDefinition{
		{
			Name:        "serial_list_ports",
			Description: "List configured UART ports and their connection/transfer-lock state.",
			InputSchema: objectSchema(map[string]any{}),
		},
		{
			Name:        "serial_read",
			Description: "Read UART bytes from a monotonic cursor. Omit cursor to read the retained tail. Preserve next_cursor for the next incremental read. Can wait briefly for new data.",
			InputSchema: objectSchema(map[string]any{
				"port":      map[string]any{"type": "string"},
				"cursor":    map[string]any{"description": "Monotonic byte cursor returned by a prior read; decimal string or integer."},
				"max_bytes": map[string]any{"type": "integer", "minimum": 1, "maximum": s.cfg.MCP.MaxReadBytes},
				"wait_ms":   map[string]any{"type": "integer", "minimum": 0, "maximum": s.cfg.MCP.MaxWait.Duration.Milliseconds()},
				"encoding":  map[string]any{"type": "string", "enum": []string{"utf8", "base64", "hex"}},
			}, "port"),
		},
		{
			Name:        "serial_read_exact",
			Description: "Read exactly count UART bytes from a cursor, waiting until the byte count is satisfied or timeout expires. Omit cursor to wait for future bytes from the current position.",
			InputSchema: objectSchema(map[string]any{
				"port":       map[string]any{"type": "string"},
				"cursor":     map[string]any{"description": "Monotonic byte cursor returned by a prior read; decimal string or integer."},
				"count":      map[string]any{"type": "integer", "minimum": 1, "maximum": s.cfg.MCP.MaxReadBytes},
				"timeout_ms": map[string]any{"type": "integer", "minimum": 0, "maximum": s.cfg.MCP.MaxWait.Duration.Milliseconds()},
				"encoding":   map[string]any{"type": "string", "enum": []string{"utf8", "base64", "hex"}},
			}, "port", "count"),
		},
		{
			Name:        "serial_write",
			Description: "Send text or base64 bytes to the shared UART console. Multiple terminal/MCP/SSH sessions may write; this fails only while XMODEM/YMODEM holds the transfer lock.",
			InputSchema: objectSchema(map[string]any{
				"port":        map[string]any{"type": "string"},
				"text":        map[string]any{"type": "string"},
				"data_base64": map[string]any{"type": "string"},
				"newline":     map[string]any{"type": "boolean", "description": "Compatibility shortcut that appends LF. Prefer line_ending."},
				"line_ending": map[string]any{"type": "string", "enum": []string{"none", "lf", "cr", "crlf"}},
			}, "port"),
		},
		{
			Name:        "serial_write_and_read",
			Description: "Remember the current UART cursor, perform a shared write, then collect response bytes until timeout, max_bytes, or an optional substring is observed. Other console sessions may interleave output; XMODEM/YMODEM blocks the write.",
			InputSchema: objectSchema(map[string]any{
				"port":        map[string]any{"type": "string"},
				"text":        map[string]any{"type": "string"},
				"data_base64": map[string]any{"type": "string"},
				"newline":     map[string]any{"type": "boolean", "description": "Compatibility shortcut that appends LF. Prefer line_ending."},
				"line_ending": map[string]any{"type": "string", "enum": []string{"none", "lf", "cr", "crlf"}},
				"timeout_ms":  map[string]any{"type": "integer", "minimum": 0, "maximum": s.cfg.MCP.MaxWait.Duration.Milliseconds()},
				"max_bytes":   map[string]any{"type": "integer", "minimum": 1, "maximum": s.cfg.MCP.MaxReadBytes},
				"until":       map[string]any{"type": "string"},
				"encoding":    map[string]any{"type": "string", "enum": []string{"utf8", "base64", "hex"}},
			}, "port"),
		},
		{
			Name:        "serial_expect",
			Description: "Read incrementally from cursor until a substring is observed, timeout expires, or max_bytes is reached. Useful for waiting for bootloader prompts without transmitting anything.",
			InputSchema: objectSchema(map[string]any{
				"port":       map[string]any{"type": "string"},
				"cursor":     map[string]any{"description": "Monotonic byte cursor; decimal string or integer."},
				"until":      map[string]any{"type": "string"},
				"timeout_ms": map[string]any{"type": "integer", "minimum": 0, "maximum": s.cfg.MCP.MaxWait.Duration.Milliseconds()},
				"max_bytes":  map[string]any{"type": "integer", "minimum": 1, "maximum": s.cfg.MCP.MaxReadBytes},
				"encoding":   map[string]any{"type": "string", "enum": []string{"utf8", "base64", "hex"}},
			}, "port", "until"),
		},
	}
}

func (s *Server) callMCPTool(ctx context.Context, name string, args map[string]any) (string, any, bool) {
	result, err := s.runMCPTool(ctx, name, args)
	if err != nil {
		payload := map[string]any{"error": err.Error()}
		b, _ := json.Marshal(payload)
		return string(b), payload, true
	}
	b, _ := json.Marshal(result)
	return string(b), result, false
}

func (s *Server) runMCPTool(ctx context.Context, name string, args map[string]any) (map[string]any, error) {
	switch name {
	case "serial_list_ports":
		ports := make([]seriald.PortStatus, 0, len(s.hub.Names()))
		for _, n := range s.hub.Names() {
			p, _ := s.hub.Port(n)
			ports = append(ports, p.Status())
		}
		return map[string]any{"ports": ports}, nil
	case "serial_read":
		p, err := s.mcpPort(args)
		if err != nil {
			return nil, err
		}
		max := clampInt(argInt(args, "max_bytes", 4096), 1, s.cfg.MCP.MaxReadBytes)
		wait := clampDuration(time.Duration(argInt(args, "wait_ms", 0))*time.Millisecond, 0, s.cfg.MCP.MaxWait.Duration)
		cursor, supplied, err := argCursor(args, "cursor")
		if err != nil {
			return nil, err
		}
		if !supplied {
			current := p.Cursor()
			if current > uint64(max) {
				cursor = current - uint64(max)
			}
		}
		data, next, truncated, err := p.WaitReadSince(ctx, cursor, max, wait)
		if err != nil && !errors.Is(err, context.Canceled) {
			return nil, err
		}
		return encodeReadResult(data, next, truncated, argString(args, "encoding", "utf8")), nil
	case "serial_read_exact":
		p, err := s.mcpPort(args)
		if err != nil {
			return nil, err
		}
		count := clampInt(argInt(args, "count", 1), 1, s.cfg.MCP.MaxReadBytes)
		timeout := clampDuration(time.Duration(argInt(args, "timeout_ms", 2000))*time.Millisecond, 0, s.cfg.MCP.MaxWait.Duration)
		cursor, supplied, err := argCursor(args, "cursor")
		if err != nil {
			return nil, err
		}
		if !supplied {
			cursor = p.Cursor()
		}
		deadline := time.Now().Add(timeout)
		var out []byte
		truncated := false
		for len(out) < count {
			remaining := time.Until(deadline)
			if remaining < 0 {
				remaining = 0
			}
			chunk, next, tr, readErr := p.WaitReadSince(ctx, cursor, count-len(out), remaining)
			if readErr != nil {
				if errors.Is(readErr, context.Canceled) {
					break
				}
				return nil, readErr
			}
			out = append(out, chunk...)
			cursor = next
			truncated = truncated || tr
			if len(chunk) == 0 || timeout == 0 || time.Now().After(deadline) {
				break
			}
		}
		result := encodeReadResult(out, cursor, truncated, argString(args, "encoding", "utf8"))
		result["requested_bytes"] = count
		result["complete"] = len(out) == count
		return result, nil
	case "serial_write":
		p, err := s.mcpPort(args)
		if err != nil {
			return nil, err
		}
		data, err := toolWriteData(args)
		if err != nil {
			return nil, err
		}
		n, err := p.Write(data)
		if err != nil {
			return nil, err
		}
		return map[string]any{"written": n, "cursor": strconv.FormatUint(p.Cursor(), 10)}, nil
	case "serial_write_and_read":
		p, err := s.mcpPort(args)
		if err != nil {
			return nil, err
		}
		data, err := toolWriteData(args)
		if err != nil {
			return nil, err
		}
		cursor := p.Cursor()
		if _, err := p.Write(data); err != nil {
			return nil, err
		}
		return s.collectUntil(ctx, p, cursor, args)
	case "serial_expect":
		p, err := s.mcpPort(args)
		if err != nil {
			return nil, err
		}
		cursor, supplied, err := argCursor(args, "cursor")
		if err != nil {
			return nil, err
		}
		if !supplied {
			cursor = p.Cursor()
		}
		return s.collectUntil(ctx, p, cursor, args)
	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}

func (s *Server) collectUntil(ctx context.Context, p *seriald.ManagedPort, cursor uint64, args map[string]any) (map[string]any, error) {
	max := clampInt(argInt(args, "max_bytes", 8192), 1, s.cfg.MCP.MaxReadBytes)
	timeout := clampDuration(time.Duration(argInt(args, "timeout_ms", 2000))*time.Millisecond, 0, s.cfg.MCP.MaxWait.Duration)
	until := []byte(argString(args, "until", ""))
	deadline := time.Now().Add(timeout)
	var out []byte
	truncated := false
	matched := false
	for len(out) < max {
		remaining := time.Until(deadline)
		if remaining < 0 {
			remaining = 0
		}
		chunk, next, tr, err := p.WaitReadSince(ctx, cursor, max-len(out), remaining)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				break
			}
			return nil, err
		}
		truncated = truncated || tr
		out = append(out, chunk...)
		cursor = next
		if len(until) > 0 && bytes.Contains(out, until) {
			matched = true
			break
		}
		if time.Now().After(deadline) || len(chunk) == 0 || timeout == 0 {
			break
		}
	}
	result := encodeReadResult(out, cursor, truncated, argString(args, "encoding", "utf8"))
	result["matched"] = matched
	if len(until) > 0 {
		result["until"] = string(until)
	}
	return result, nil
}

func (s *Server) mcpPort(args map[string]any) (*seriald.ManagedPort, error) {
	name := argString(args, "port", "")
	if name == "" {
		return nil, errors.New("port is required")
	}
	p, ok := s.hub.Port(name)
	if !ok {
		return nil, fmt.Errorf("unknown serial port %q", name)
	}
	return p, nil
}

func toolWriteData(args map[string]any) ([]byte, error) {
	text, hasText := args["text"].(string)
	encoded, hasBase64 := args["data_base64"].(string)
	if hasText && hasBase64 && text != "" && encoded != "" {
		return nil, errors.New("set only one of text or data_base64")
	}
	var data []byte
	var err error
	if encoded != "" {
		data, err = base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("decode data_base64: %w", err)
		}
	} else {
		data = []byte(text)
	}
	lineEnding := argString(args, "line_ending", "none")
	if lineEnding == "none" && argBool(args, "newline", false) {
		lineEnding = "lf"
	}
	switch lineEnding {
	case "none", "":
	case "lf":
		data = append(data, '\n')
	case "cr":
		data = append(data, '\r')
	case "crlf":
		data = append(data, '\r', '\n')
	default:
		return nil, fmt.Errorf("invalid line_ending %q", lineEnding)
	}
	if len(data) == 0 {
		return nil, errors.New("text or data_base64 is required")
	}
	if len(data) > 1<<20 {
		return nil, errors.New("serial_write is limited to 1 MiB; use the web X/YMODEM transfer API for files")
	}
	return data, nil
}

func encodeReadResult(data []byte, next uint64, truncated bool, encoding string) map[string]any {
	result := map[string]any{
		"next_cursor": strconv.FormatUint(next, 10),
		"bytes":       len(data),
		"truncated":   truncated,
		"encoding":    encoding,
	}
	switch encoding {
	case "base64":
		result["data"] = base64.StdEncoding.EncodeToString(data)
	case "hex":
		result["data"] = hex.EncodeToString(data)
	default:
		result["encoding"] = "utf8"
		result["data"] = string(data)
	}
	return result
}

func argString(args map[string]any, key, def string) string {
	if v, ok := args[key].(string); ok {
		return v
	}
	return def
}

func argBool(args map[string]any, key string, def bool) bool {
	if v, ok := args[key].(bool); ok {
		return v
	}
	return def
}

func argInt(args map[string]any, key string, def int) int {
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case json.Number:
		i, _ := v.Int64()
		return int(i)
	case int:
		return v
	default:
		return def
	}
}

func argCursor(args map[string]any, key string) (uint64, bool, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return 0, false, nil
	}
	switch n := v.(type) {
	case string:
		parsed, err := strconv.ParseUint(n, 10, 64)
		return parsed, true, err
	case float64:
		if n < 0 || n != float64(uint64(n)) {
			return 0, true, errors.New("cursor must be a non-negative integer or decimal string")
		}
		return uint64(n), true, nil
	default:
		return 0, true, errors.New("cursor must be a non-negative integer or decimal string")
	}
}

func clampInt(v, min, max int) int {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

func clampDuration(v, min, max time.Duration) time.Duration {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}
