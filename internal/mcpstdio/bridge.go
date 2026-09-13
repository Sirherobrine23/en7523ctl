package mcpstdio

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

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

	writeMu sync.Mutex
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
	return nil
}

// Serve reads one JSON-RPC message per line, as required by MCP stdio, and
// forwards requests concurrently. Responses are serialized onto stdout so
// bytes from separate JSON-RPC messages can never interleave.
func (b *Bridge) Serve(ctx context.Context) error {
	if err := b.normalize(); err != nil {
		return err
	}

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
		case <-ctx.Done():
			wg.Wait()
			return ctx.Err()
		case sem <- struct{}{}:
		}

		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			b.forward(ctx, payload)
		}()
	}

	err := scanner.Err()
	wg.Wait()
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

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.Client.BaseURL+b.Path, bytes.NewReader(payload))
	if err != nil {
		b.handleTransportError(envelope.ID, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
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
