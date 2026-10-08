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
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/seriald"
)

const (
	mcpInlineTransferLimit = 4 << 20
	mcpMaxRequestBytes     = 8 << 20
)

type toolDefinition struct {
	Name        string
	Description string
	InputSchema map[string]any
}

// newMCPHandler delegates the protocol and transport lifecycle to the SDK.
// UART cursors and watch ownership are daemon state, independent of MCP sessions.
func (s *Server) newMCPHandler() http.Handler {
	server := mcp.NewServer(&mcp.Implementation{Name: "en7523ctl", Version: "1"}, &mcp.ServerOptions{
		Instructions: "Use serial_list_ports first. Preserve next_cursor from serial_read/serial_write_and_read for incremental UART reads. Cursors are monotonic byte offsets for the daemon lifetime.",
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
			c.TTLMs = 30000
			c.CacheScope = "private"
		},
	})
	for _, definition := range s.mcpTools() {
		mcp.AddTool(server, &mcp.Tool{
			Name: definition.Name, Description: definition.Description, InputSchema: definition.InputSchema,
		}, func(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
			owner := "anonymous"
			if req.Extra != nil {
				if id := strings.TrimSpace(req.Extra.Header.Get("X-En7523ctl-MCP-Client")); id != "" {
					if len(id) > 128 {
						return nil, nil, errors.New("MCP client id is too long")
					}
					owner = id
				}
			}
			ctx = context.WithValue(ctx, mcpOwnerContextKey{}, owner)
			result, err := s.runMCPTool(ctx, req.Params.Name, args)
			if err != nil {
				payload := map[string]any{"error": err.Error()}
				text, _ := json.Marshal(payload)
				return &mcp.CallToolResult{
					Content:           []mcp.Content{&mcp.TextContent{Text: string(text)}},
					StructuredContent: payload, IsError: true,
				}, nil, nil
			}
			return nil, result, nil
		})
	}
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, MaxRequestBodyBytes: mcpMaxRequestBytes,
		PropagateRequestCancellation: true,
	})
}

func objectSchema(properties map[string]any, required ...string) map[string]any {
	m := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}

func (s *Server) mcpTools() []toolDefinition {
	cursorProp := map[string]any{"description": "Monotonic UART byte cursor returned by a prior read; decimal string or integer."}
	encodingProp := map[string]any{"type": "string", "enum": []string{"utf8", "base64", "hex"}}
	return []toolDefinition{
		{Name: "serial_list_ports", Description: "List configured UART ports and their connection/transfer-lock state.", InputSchema: objectSchema(map[string]any{})},
		{Name: "serial_port_status", Description: "Get status for one configured UART.", InputSchema: objectSchema(map[string]any{"port": map[string]any{"type": "string"}}, "port")},
		{Name: "serial_tail", Description: "Return the most recent bytes retained in the in-memory UART ring without waiting.", InputSchema: objectSchema(map[string]any{
			"port": map[string]any{"type": "string"}, "max_bytes": map[string]any{"type": "integer", "minimum": 1, "maximum": s.cfg.MCP.MaxReadBytes}, "encoding": encodingProp,
		}, "port")},
		{Name: "serial_read", Description: "Read UART bytes from a monotonic cursor. Omit cursor to read the retained tail. Preserve next_cursor for incremental reads.", InputSchema: objectSchema(map[string]any{
			"port": map[string]any{"type": "string"}, "cursor": cursorProp, "max_bytes": map[string]any{"type": "integer", "minimum": 1, "maximum": s.cfg.MCP.MaxReadBytes}, "wait_ms": map[string]any{"type": "integer", "minimum": 0, "maximum": s.cfg.MCP.MaxWait.Duration.Milliseconds()}, "encoding": encodingProp,
		}, "port")},
		{Name: "serial_read_exact", Description: "Read exactly count UART bytes from a cursor, waiting until satisfied or timeout expires.", InputSchema: objectSchema(map[string]any{
			"port": map[string]any{"type": "string"}, "cursor": cursorProp, "count": map[string]any{"type": "integer", "minimum": 1, "maximum": s.cfg.MCP.MaxReadBytes}, "timeout_ms": map[string]any{"type": "integer", "minimum": 0, "maximum": s.cfg.MCP.MaxWait.Duration.Milliseconds()}, "encoding": encodingProp,
		}, "port", "count")},
		{Name: "serial_write", Description: "Send text or base64 bytes to the shared UART. Fails while XMODEM/YMODEM owns the transfer lock.", InputSchema: objectSchema(writeSchemaProps(), "port")},
		{Name: "serial_write_and_read", Description: "Remember the cursor, write shared UART data, then collect response bytes until timeout/max_bytes/substring.", InputSchema: objectSchema(mergeSchema(writeSchemaProps(), map[string]any{
			"timeout_ms": map[string]any{"type": "integer", "minimum": 0, "maximum": s.cfg.MCP.MaxWait.Duration.Milliseconds()}, "max_bytes": map[string]any{"type": "integer", "minimum": 1, "maximum": s.cfg.MCP.MaxReadBytes}, "until": map[string]any{"type": "string"}, "encoding": encodingProp,
		}), "port")},
		{Name: "serial_expect", Description: "Wait for a substring in UART RX without transmitting anything.", InputSchema: objectSchema(map[string]any{
			"port": map[string]any{"type": "string"}, "cursor": cursorProp, "until": map[string]any{"type": "string"}, "timeout_ms": map[string]any{"type": "integer", "minimum": 0, "maximum": s.cfg.MCP.MaxWait.Duration.Milliseconds()}, "max_bytes": map[string]any{"type": "integer", "minimum": 1, "maximum": s.cfg.MCP.MaxReadBytes}, "encoding": encodingProp,
		}, "port", "until")},
		{Name: "serial_watch_add", Description: "Create a persistent UART RX watch. With mcp --local, matching watches with notify=true generate notifications/en7523ctl/serial_match notifications. HTTP clients can use serial_watch_poll.", InputSchema: objectSchema(map[string]any{
			"port": map[string]any{"type": "string"}, "pattern": map[string]any{"type": "string"}, "match_type": map[string]any{"type": "string", "enum": []string{"contains", "exact_line", "regex"}}, "case_sensitive": map[string]any{"type": "boolean"}, "once": map[string]any{"type": "boolean"}, "notify": map[string]any{"type": "boolean"}, "cursor": cursorProp,
		}, "port", "pattern")},
		{Name: "serial_watch_list", Description: "List persistent UART watches created by this MCP client.", InputSchema: objectSchema(map[string]any{})},
		{Name: "serial_watch_remove", Description: "Remove a persistent UART watch.", InputSchema: objectSchema(map[string]any{"watch_id": map[string]any{"type": "string"}}, "watch_id")},
		{Name: "serial_watch_poll", Description: "Long-poll matched events for one persistent UART watch. Useful for stateless HTTP MCP clients; mcp --local also pushes notifications automatically.", InputSchema: objectSchema(map[string]any{
			"watch_id": map[string]any{"type": "string"}, "after_event": map[string]any{"description": "Event cursor returned by a previous poll; decimal string or integer."}, "wait_ms": map[string]any{"type": "integer", "minimum": 0, "maximum": s.cfg.MCP.MaxWait.Duration.Milliseconds()}, "max_events": map[string]any{"type": "integer", "minimum": 1, "maximum": 128},
		}, "watch_id")},
		{Name: "serial_xmodem_send", Description: "Send inline base64 data using XMODEM/XMODEM-1K. For large files with mcp --local prefer serial_xmodem_send_file.", InputSchema: objectSchema(map[string]any{"port": map[string]any{"type": "string"}, "data_base64": map[string]any{"type": "string"}, "one_k": map[string]any{"type": "boolean"}}, "port", "data_base64")},
		{Name: "serial_xmodem_receive", Description: "Receive XMODEM into an inline base64 result. For large data with mcp --local prefer serial_xmodem_receive_file.", InputSchema: objectSchema(map[string]any{"port": map[string]any{"type": "string"}}, "port")},
		{Name: "serial_ymodem_send", Description: "Send inline base64 data using YMODEM.", InputSchema: objectSchema(map[string]any{"port": map[string]any{"type": "string"}, "data_base64": map[string]any{"type": "string"}, "filename": map[string]any{"type": "string"}}, "port", "data_base64", "filename")},
		{Name: "serial_ymodem_receive", Description: "Receive one YMODEM file into an inline base64 result.", InputSchema: objectSchema(map[string]any{"port": map[string]any{"type": "string"}}, "port")},
		{Name: "serial_xmodem_send_file", Description: "LOCAL STDIO ONLY: send a file path from the MCP process filesystem with XMODEM/XMODEM-1K. Relative paths resolve against the mcp --local PWD.", InputSchema: objectSchema(map[string]any{"port": map[string]any{"type": "string"}, "path": map[string]any{"type": "string"}, "one_k": map[string]any{"type": "boolean"}}, "port", "path")},
		{Name: "serial_xmodem_receive_file", Description: "LOCAL STDIO ONLY: receive XMODEM and save it in the mcp --local process filesystem.", InputSchema: objectSchema(map[string]any{"port": map[string]any{"type": "string"}, "path": map[string]any{"type": "string"}}, "port")},
		{Name: "serial_ymodem_send_file", Description: "LOCAL STDIO ONLY: send a file path from the mcp --local process filesystem with YMODEM.", InputSchema: objectSchema(map[string]any{"port": map[string]any{"type": "string"}, "path": map[string]any{"type": "string"}, "filename": map[string]any{"type": "string"}}, "port", "path")},
		{Name: "serial_ymodem_receive_file", Description: "LOCAL STDIO ONLY: receive YMODEM and save it under a directory in the mcp --local process filesystem.", InputSchema: objectSchema(map[string]any{"port": map[string]any{"type": "string"}, "dir": map[string]any{"type": "string"}}, "port")},
		{Name: "serial_log_tail", Description: "Read the tail of the current per-boot log for one UART.", InputSchema: objectSchema(logTailSchema(encodingProp), "port")},
		{Name: "serial_global_log_tail", Description: "Read the tail of the append-only raw global log for one UART.", InputSchema: objectSchema(logTailSchema(encodingProp), "port")},
		{Name: "serial_unified_log_tail", Description: "Read the daemon-wide unified UART log; compose=true renders NDJSON records as readable lines.", InputSchema: objectSchema(map[string]any{"max_bytes": map[string]any{"type": "integer", "minimum": 1, "maximum": s.cfg.MCP.MaxReadBytes}, "encoding": encodingProp, "compose": map[string]any{"type": "boolean"}})},
		{Name: "tftp_status", Description: "Report TFTP server configuration, counters, active transfers, and recent transfers.", InputSchema: objectSchema(map[string]any{})},
		{Name: "tftp_list", Description: "List files visible to the running TFTP server.", InputSchema: objectSchema(map[string]any{"subdir": map[string]any{"type": "string"}})},
		{Name: "tftp_find", Description: "Resolve a filename exactly as a TFTP RRQ would resolve it.", InputSchema: objectSchema(map[string]any{"filename": map[string]any{"type": "string"}}, "filename")},
	}
}

func writeSchemaProps() map[string]any {
	return map[string]any{
		"port": map[string]any{"type": "string"}, "text": map[string]any{"type": "string"}, "data_base64": map[string]any{"type": "string"}, "newline": map[string]any{"type": "boolean"}, "line_ending": map[string]any{"type": "string", "enum": []string{"none", "lf", "cr", "crlf"}},
	}
}

func logTailSchema(encoding any) map[string]any {
	return map[string]any{"port": map[string]any{"type": "string"}, "max_bytes": map[string]any{"type": "integer", "minimum": 1}, "encoding": encoding}
}

func mergeSchema(a, b map[string]any) map[string]any {
	out := make(map[string]any, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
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
	case "serial_port_status":
		p, err := s.mcpPort(args)
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": p.Status(), "cursor": strconv.FormatUint(p.Cursor(), 10)}, nil
	case "serial_tail":
		p, err := s.mcpPort(args)
		if err != nil {
			return nil, err
		}
		max := clampInt(argInt(args, "max_bytes", 4096), 1, s.cfg.MCP.MaxReadBytes)
		return encodeReadResult(p.Tail(max), p.Cursor(), false, argString(args, "encoding", "utf8")), nil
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
	case "serial_watch_add":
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
		parent := s.rootCtx
		if parent == nil {
			parent = context.Background()
		}
		spec, err := s.watches.add(parent, mcpOwner(ctx), p, argString(args, "port", ""), argString(args, "pattern", ""), argString(args, "match_type", "contains"), argBool(args, "case_sensitive", true), argBool(args, "once", true), argBool(args, "notify", true), cursor)
		if err != nil {
			return nil, err
		}
		return map[string]any{"watch": spec, "notification_method": "notifications/en7523ctl/serial_match"}, nil
	case "serial_watch_list":
		return map[string]any{"watches": s.watches.list(mcpOwner(ctx))}, nil
	case "serial_watch_remove":
		id := argString(args, "watch_id", "")
		if id == "" {
			return nil, errors.New("watch_id is required")
		}
		if !s.watches.removeOwned(id, mcpOwner(ctx)) {
			return nil, fmt.Errorf("watch %q not found", id)
		}
		return map[string]any{"removed": id}, nil
	case "serial_watch_poll":
		id := argString(args, "watch_id", "")
		if id == "" {
			return nil, errors.New("watch_id is required")
		}
		after, _, err := argCursor(args, "after_event")
		if err != nil {
			return nil, err
		}
		wait := clampDuration(time.Duration(argInt(args, "wait_ms", 25000))*time.Millisecond, 0, s.cfg.MCP.MaxWait.Duration)
		max := clampInt(argInt(args, "max_events", 16), 1, 128)
		events, next, err := s.watches.poll(ctx, mcpOwner(ctx), id, after, max, wait, false)
		if err != nil && !errors.Is(err, context.Canceled) {
			return nil, err
		}
		return map[string]any{"events": events, "next_event": strconv.FormatUint(next, 10)}, nil
	case "serial_xmodem_send":
		p, err := s.mcpPort(args)
		if err != nil {
			return nil, err
		}
		data, err := inlineTransferData(args)
		if err != nil {
			return nil, err
		}
		if err := p.XModemSend(ctx, data, argBool(args, "one_k", false), nil); err != nil {
			return nil, err
		}
		return map[string]any{"protocol": "xmodem", "sent": len(data), "one_k": argBool(args, "one_k", false)}, nil
	case "serial_xmodem_receive":
		p, err := s.mcpPort(args)
		if err != nil {
			return nil, err
		}
		data, err := p.XModemReceive(ctx, nil)
		if err != nil {
			return nil, err
		}
		if len(data) > mcpInlineTransferLimit {
			return nil, fmt.Errorf("received %d bytes, larger than MCP inline limit %d; use serial_xmodem_receive_file with mcp --local", len(data), mcpInlineTransferLimit)
		}
		return map[string]any{"protocol": "xmodem", "bytes": len(data), "data_base64": base64.StdEncoding.EncodeToString(data)}, nil
	case "serial_ymodem_send":
		p, err := s.mcpPort(args)
		if err != nil {
			return nil, err
		}
		data, err := inlineTransferData(args)
		if err != nil {
			return nil, err
		}
		filename := path.Base(argString(args, "filename", "transfer.bin"))
		if filename == "." || filename == "" {
			filename = "transfer.bin"
		}
		if err := p.YModemSend(ctx, data, filename, nil); err != nil {
			return nil, err
		}
		return map[string]any{"protocol": "ymodem", "sent": len(data), "filename": filename}, nil
	case "serial_ymodem_receive":
		p, err := s.mcpPort(args)
		if err != nil {
			return nil, err
		}
		filename, data, err := p.YModemReceive(ctx, nil)
		if err != nil {
			return nil, err
		}
		if len(data) > mcpInlineTransferLimit {
			return nil, fmt.Errorf("received %d bytes, larger than MCP inline limit %d; use serial_ymodem_receive_file with mcp --local", len(data), mcpInlineTransferLimit)
		}
		return map[string]any{"protocol": "ymodem", "filename": path.Base(filename), "bytes": len(data), "data_base64": base64.StdEncoding.EncodeToString(data)}, nil
	case "serial_xmodem_send_file", "serial_xmodem_receive_file", "serial_ymodem_send_file", "serial_ymodem_receive_file":
		return nil, errors.New("this tool requires the local stdio bridge: run en7523ctl mcp --local")
	case "serial_log_tail", "serial_global_log_tail":
		p, err := s.mcpPort(args)
		if err != nil {
			return nil, err
		}
		max := clampInt(argInt(args, "max_bytes", 16<<10), 1, s.cfg.MCP.MaxReadBytes)
		var buf bytes.Buffer
		if name == "serial_log_tail" {
			err = p.CopyLog(&buf, int64(max))
		} else {
			err = p.CopyGlobalLog(&buf, int64(max))
		}
		if err != nil {
			return nil, err
		}
		return encodeBlobResult(buf.Bytes(), argString(args, "encoding", "utf8")), nil
	case "serial_unified_log_tail":
		max := clampInt(argInt(args, "max_bytes", 16<<10), 1, s.cfg.MCP.MaxReadBytes)
		var buf bytes.Buffer
		var err error
		if argBool(args, "compose", false) {
			err = s.hub.CopyUnifiedGlobalLogCompose(&buf, int64(max))
		} else {
			err = s.hub.CopyUnifiedGlobalLog(&buf, int64(max))
		}
		if err != nil {
			return nil, err
		}
		result := encodeBlobResult(buf.Bytes(), argString(args, "encoding", "utf8"))
		result["compose"] = argBool(args, "compose", false)
		return result, nil
	case "tftp_status":
		if s.tftp == nil {
			return map[string]any{"running": false}, nil
		}
		return map[string]any{"running": true, "listen": s.tftp.Addr(), "root": s.tftp.Root(), "upload_dir": s.tftp.UploadDir(), "search_dirs": s.tftp.SearchDirs(), "recursive": s.tftp.Recursive(), "max_lookup_depth": s.tftp.MaxLookupDepth(), "engine": s.tftp.Engine(), "writable": s.tftp.Writable(), "stats": s.tftp.Stats(), "active": s.tftp.Transfers(), "recent": s.tftp.Recent()}, nil
	case "tftp_list":
		if s.tftp == nil {
			return nil, errors.New("tftp server is not running")
		}
		entries, err := s.tftp.List(argString(args, "subdir", ""))
		if err != nil {
			return nil, err
		}
		return map[string]any{"entries": entries}, nil
	case "tftp_find":
		if s.tftp == nil {
			return nil, errors.New("tftp server is not running")
		}
		filename := argString(args, "filename", "")
		if filename == "" {
			return nil, errors.New("filename is required")
		}
		resolved, err := s.tftp.Find(filename)
		if err != nil {
			return nil, err
		}
		return map[string]any{"filename": filename, "path": resolved, "relative": s.tftp.RelativePath(resolved)}, nil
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

func inlineTransferData(args map[string]any) ([]byte, error) {
	encoded := argString(args, "data_base64", "")
	if encoded == "" {
		return nil, errors.New("data_base64 is required")
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode data_base64: %w", err)
	}
	if len(data) > mcpInlineTransferLimit {
		return nil, fmt.Errorf("inline transfer is limited to %d bytes; use the *_file tool with en7523ctl mcp --local", mcpInlineTransferLimit)
	}
	return data, nil
}

func encodeBlobResult(data []byte, encoding string) map[string]any {
	result := map[string]any{"bytes": len(data), "encoding": encoding}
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
