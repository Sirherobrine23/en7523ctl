package mcpstdio

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/daemonclient"
)

const (
	DefaultPath       = "/mcp"
	DefaultMaxMessage = 8 << 20
)

// Bridge exposes a stdio MCP transport and forwards each JSON-RPC message to
// the MCP HTTP endpoint of a running en7523ctl daemon. Stdin/stdout remain
// strictly protocol-only; diagnostics are written to Stderr.
type Bridge struct {
	Client          *daemonclient.Client
	Path            string
	Stdin           io.Reader
	Stdout          io.Writer
	Stderr          io.Writer
	MaxMessageBytes int
	ClientID        string

	writeMu   sync.Mutex
	eventOnce sync.Once
}

type requestEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type modernMetaEnvelope struct {
	Meta map[string]json.RawMessage `json:"_meta"`
}

func (b *Bridge) normalize() error {
	if b.Client == nil {
		return errors.New("MCP stdio bridge requires a daemon client")
	}
	if b.Stdin == nil {
		return errors.New("MCP stdio bridge requires stdin")
	}
	if b.Stdout == nil {
		return errors.New("MCP stdio bridge requires stdout")
	}
	if b.Stderr == nil {
		b.Stderr = io.Discard
	}
	if b.Path == "" {
		b.Path = DefaultPath
	}
	if !strings.HasPrefix(b.Path, "/") {
		b.Path = "/" + b.Path
	}
	if b.MaxMessageBytes <= 0 {
		b.MaxMessageBytes = DefaultMaxMessage
	}
	if b.ClientID == "" {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return fmt.Errorf("generate MCP bridge client id: %w", err)
		}
		b.ClientID = hex.EncodeToString(id[:])
	}
	return nil
}

// Serve reads one JSON-RPC message per line, as required by MCP stdio, and
// forwards requests concurrently. Responses are serialized onto stdout so
// bytes from separate JSON-RPC messages can never interleave.
func (b *Bridge) Serve(ctx context.Context) error {
	if err := b.normalize(); err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	scanner := bufio.NewScanner(b.Stdin)
	scanner.Buffer(make([]byte, 64<<10), b.MaxMessageBytes)

	var wg sync.WaitGroup
	sem := make(chan struct{}, 32)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		payload := append([]byte(nil), line...)

		select {
		case <-runCtx.Done():
			wg.Wait()
			return runCtx.Err()
		case sem <- struct{}{}:
		}

		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			b.forward(runCtx, payload)
		}()
	}

	err := scanner.Err()
	wg.Wait()
	cancel()
	if err != nil {
		return fmt.Errorf("MCP stdio read: %w", err)
	}
	return nil
}

func (b *Bridge) forward(ctx context.Context, payload []byte) {
	var envelope requestEnvelope
	if err := json.Unmarshal(payload, &envelope); err != nil || envelope.JSONRPC != "2.0" || envelope.Method == "" {
		b.writeLocalError(nil, -32700, "invalid JSON-RPC request")
		return
	}

	if envelope.Method == "tools/call" {
		if handled := b.handleLocalTool(ctx, envelope); handled {
			return
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.Client.BaseURL+b.Path, bytes.NewReader(payload))
	if err != nil {
		b.handleTransportError(envelope.ID, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-En7523ctl-MCP-Client", b.ClientID)
	if b.Client.Token != "" {
		req.Header.Set("Authorization", "Bearer "+b.Client.Token)
	}
	setMCPHeaders(req, envelope)

	resp, err := b.Client.HTTP.Do(req)
	if err != nil {
		b.handleTransportError(envelope.ID, err)
		return
	}
	defer resp.Body.Close()

	// Notifications intentionally produce no stdio response. The daemon uses
	// HTTP 202 for these, which maps naturally to MCP stdio semantics.
	if resp.StatusCode == http.StatusAccepted && isNotification(envelope.ID) {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return
	}

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, int64(b.MaxMessageBytes)+1))
	if readErr != nil {
		b.handleTransportError(envelope.ID, readErr)
		return
	}
	if len(body) > b.MaxMessageBytes {
		b.handleTransportError(envelope.ID, fmt.Errorf("daemon MCP response exceeds %d bytes", b.MaxMessageBytes))
		return
	}
	body = bytes.TrimSpace(body)

	if len(body) > 0 && json.Valid(body) {
		var response struct {
			JSONRPC string `json:"jsonrpc"`
		}
		if json.Unmarshal(body, &response) == nil && response.JSONRPC == "2.0" {
			b.writeProtocol(body)
			if toolCallName(envelope.Params) == "serial_watch_add" {
				b.startEventPump(ctx)
			}
			return
		}
	}

	if isNotification(envelope.ID) {
		fmt.Fprintf(b.Stderr, "en7523ctl MCP daemon returned HTTP %s for notification %s\n", resp.Status, envelope.Method)
		return
	}
	if len(body) > 512 {
		body = body[:512]
	}
	message := fmt.Sprintf("daemon MCP HTTP %s", resp.Status)
	if len(body) > 0 {
		message += ": " + string(body)
	}
	b.writeLocalError(envelope.ID, -32000, message)
}

type toolCallEnvelope struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
	Meta      map[string]any `json:"_meta"`
}

func toolCallName(params json.RawMessage) string {
	var call toolCallEnvelope
	if len(params) == 0 || json.Unmarshal(params, &call) != nil {
		return ""
	}
	return call.Name
}

func (b *Bridge) handleLocalTool(ctx context.Context, envelope requestEnvelope) bool {
	var call toolCallEnvelope
	if json.Unmarshal(envelope.Params, &call) != nil {
		return false
	}
	switch call.Name {
	case "serial_xmodem_send_file", "serial_xmodem_receive_file", "serial_ymodem_send_file", "serial_ymodem_receive_file":
	default:
		return false
	}

	if isNotification(envelope.ID) {
		fmt.Fprintf(b.Stderr, "en7523ctl MCP local file tool %s requires a request id\n", call.Name)
		return true
	}
	args := call.Arguments
	port, _ := args["port"].(string)
	if port == "" {
		b.writeToolResult(envelope, map[string]any{"error": "port is required"}, true)
		return true
	}

	var result map[string]any
	var err error
	switch call.Name {
	case "serial_xmodem_send_file":
		file, _ := args["path"].(string)
		if file == "" {
			err = errors.New("path is required")
			break
		}
		err = b.Client.SendFile(ctx, port, file, "xmodem", "", boolArg(args, "one_k"), nil)
		if err == nil {
			result = map[string]any{"protocol": "xmodem", "path": file, "sent": true, "one_k": boolArg(args, "one_k")}
		}
	case "serial_ymodem_send_file":
		file, _ := args["path"].(string)
		if file == "" {
			err = errors.New("path is required")
			break
		}
		remote, _ := args["filename"].(string)
		err = b.Client.SendFile(ctx, port, file, "ymodem", remote, false, nil)
		if err == nil {
			result = map[string]any{"protocol": "ymodem", "path": file, "filename": remote, "sent": true}
		}
	case "serial_xmodem_receive_file":
		dst, _ := args["path"].(string)
		local, n, recvErr := b.Client.ReceiveFile(ctx, port, "xmodem", dst)
		err = recvErr
		if err == nil {
			result = map[string]any{"protocol": "xmodem", "path": local, "bytes": n}
		}
	case "serial_ymodem_receive_file":
		dir, _ := args["dir"].(string)
		if dir == "" {
			dir = "."
		}
		local, n, recvErr := b.Client.ReceiveFile(ctx, port, "ymodem", dir)
		err = recvErr
		if err == nil {
			result = map[string]any{"protocol": "ymodem", "path": local, "bytes": n}
		}
	}
	if err != nil {
		b.writeToolResult(envelope, map[string]any{"error": err.Error()}, true)
		return true
	}
	b.writeToolResult(envelope, result, false)
	return true
}

func boolArg(args map[string]any, key string) bool {
	v, _ := args[key].(bool)
	return v
}

func (b *Bridge) writeToolResult(envelope requestEnvelope, structured map[string]any, isErr bool) {
	text, _ := json.Marshal(structured)
	result := map[string]any{
		"content":           []map[string]any{{"type": "text", "text": string(text)}},
		"structuredContent": structured,
		"isError":           isErr,
	}
	var meta modernMetaEnvelope
	if json.Unmarshal(envelope.Params, &meta) == nil && meta.Meta != nil {
		if _, ok := meta.Meta["io.modelcontextprotocol/protocolVersion"]; ok {
			result["resultType"] = "complete"
			result["_meta"] = map[string]any{"io.modelcontextprotocol/serverInfo": map[string]string{"name": "en7523ctl", "version": "1"}}
		}
	}
	payload, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(envelope.ID), "result": result})
	b.writeProtocol(payload)
}

func (b *Bridge) startEventPump(ctx context.Context) {
	b.eventOnce.Do(func() { go b.eventPump(ctx) })
}

type watchEventsResponse struct {
	Events     []map[string]any `json:"events"`
	NextCursor string           `json:"next_cursor"`
}

func (b *Bridge) eventPump(ctx context.Context) {
	var cursor uint64
	for ctx.Err() == nil {
		endpoint, err := url.Parse(b.Client.BaseURL + "/api/mcp/events")
		if err != nil {
			return
		}
		q := endpoint.Query()
		q.Set("cursor", strconv.FormatUint(cursor, 10))
		q.Set("wait_ms", "25000")
		endpoint.RawQuery = q.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return
		}
		req.Header.Set("X-En7523ctl-MCP-Client", b.ClientID)
		if b.Client.Token != "" {
			req.Header.Set("Authorization", "Bearer "+b.Client.Token)
		}
		resp, err := b.Client.HTTP.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			time.Sleep(time.Second)
			continue
		}
		var envelope watchEventsResponse
		if resp.StatusCode/100 == 2 {
			_ = json.NewDecoder(io.LimitReader(resp.Body, int64(b.MaxMessageBytes))).Decode(&envelope)
		}
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			if resp.StatusCode == http.StatusNotFound {
				return
			}
			time.Sleep(time.Second)
			continue
		}
		if next, err := strconv.ParseUint(envelope.NextCursor, 10, 64); err == nil {
			cursor = next
		}
		for _, event := range envelope.Events {
			payload, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"method":  "notifications/en7523ctl/serial_match",
				"params":  event,
			})
			b.writeProtocol(payload)
		}
	}
}

func setMCPHeaders(req *http.Request, envelope requestEnvelope) {
	var params modernMetaEnvelope
	if len(envelope.Params) == 0 || json.Unmarshal(envelope.Params, &params) != nil || params.Meta == nil {
		return
	}
	var version string
	if raw, ok := params.Meta["io.modelcontextprotocol/protocolVersion"]; ok {
		_ = json.Unmarshal(raw, &version)
	}
	if version == "" {
		return
	}

	// Streamable HTTP carries these values in headers. A stdio peer has no HTTP
	// headers, so the bridge reconstructs them from the JSON-RPC envelope.
	req.Header.Set("MCP-Protocol-Version", version)
	req.Header.Set("Mcp-Method", envelope.Method)
	if envelope.Method == "tools/call" {
		var call struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(envelope.Params, &call) == nil && call.Name != "" {
			req.Header.Set("Mcp-Name", call.Name)
		}
	}
}

func isNotification(id json.RawMessage) bool {
	trimmed := bytes.TrimSpace(id)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func (b *Bridge) handleTransportError(id json.RawMessage, err error) {
	if isNotification(id) {
		fmt.Fprintf(b.Stderr, "en7523ctl MCP transport error: %v\n", err)
		return
	}
	b.writeLocalError(id, -32000, "en7523ctl daemon unavailable: "+err.Error())
}

func (b *Bridge) writeLocalError(id json.RawMessage, code int, message string) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	payload, _ := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{
		JSONRPC: "2.0",
		ID:      id,
		Error: struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}{Code: code, Message: message},
	})
	b.writeProtocol(payload)
}

func (b *Bridge) writeProtocol(payload []byte) {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	_, _ = b.Stdout.Write(payload)
	_, _ = b.Stdout.Write([]byte{'\n'})
}
