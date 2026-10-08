package mcpstdio

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/daemonclient"
)

const (
	DefaultPath       = "/mcp"
	DefaultMaxMessage = 8 << 20
)

// Bridge serves an SDK MCP server over stdio and uses an SDK MCP client for
// the daemon's Streamable HTTP endpoint. UART ownership stays in the daemon;
// only the four local-file transfer tools access this process's filesystem.
type Bridge struct {
	Client          *daemonclient.Client
	Path            string
	Stdin           io.Reader
	Stdout          io.Writer
	Stderr          io.Writer
	MaxMessageBytes int
	ClientID        string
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
	if len(b.ClientID) > 128 {
		return errors.New("MCP client id is too long")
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

func (b *Bridge) Serve(ctx context.Context) error {
	if err := b.normalize(); err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(b.Stderr, nil))

	// Copy the HTTP client; adding MCP headers must not mutate a client's
	// shared transport or affect its non-MCP operations.
	httpClient := *http.DefaultClient
	if b.Client.HTTP != nil {
		httpClient = *b.Client.HTTP
	}
	httpClient.Transport = &headerTransport{
		base: httpClient.Transport, token: b.Client.Token, owner: b.ClientID,
	}
	upstreamClient := mcp.NewClient(&mcp.Implementation{Name: "en7523ctl-stdio", Version: "1"}, &mcp.ClientOptions{Logger: logger})
	upstream, err := upstreamClient.Connect(runCtx, &mcp.StreamableClientTransport{
		Endpoint: b.Client.BaseURL + b.Path, HTTPClient: &httpClient,
		DisableStandaloneSSE: true, MaxEventSize: b.MaxMessageBytes,
	}, nil)
	if err != nil {
		return fmt.Errorf("connect to daemon MCP: %w", err)
	}
	defer upstream.Close()

	server := mcp.NewServer(&mcp.Implementation{Name: "en7523ctl", Version: "1"}, &mcp.ServerOptions{
		Logger: logger, Instructions: "Use serial_list_ports first, then preserve UART cursors for incremental reads. Local-file transfer paths resolve against this process's working directory.",
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
			c.TTLMs = 30000
			c.CacheScope = "private"
		},
	})

	reader, ok := b.Stdin.(io.ReadCloser)
	if !ok {
		reader = io.NopCloser(b.Stdin)
	}
	conn, err := (&mcp.IOTransport{
		Reader: reader, Writer: &boundedWriter{Writer: b.Stdout, max: b.MaxMessageBytes},
		MaxLineLength: b.MaxMessageBytes,
	}).Connect(runCtx)
	if err != nil {
		return err
	}
	defer conn.Close()

	var eventOnce sync.Once
	var eventWG sync.WaitGroup
	defer func() {
		cancel()
		eventWG.Wait()
	}()
	// The SDK connection serializes these application-specific notifications
	// with its own responses. No second JSON-RPC encoder writes to stdout.
	startEvents := func() {
		eventOnce.Do(func() {
			eventWG.Add(1)
			go func() {
				defer eventWG.Done()
				b.eventPump(runCtx, conn)
			}()
		})
	}

	// Tools handles pagination; preserve the daemon's schemas and tool names.
	for tool, err := range upstream.Tools(runCtx, nil) {
		if err != nil {
			return fmt.Errorf("list daemon MCP tools: %w", err)
		}
		mcp.AddTool(server, tool, func(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
			// Also release in-flight daemon requests when the stdio process exits.
			callCtx, stop := context.WithCancel(ctx)
			stopOnExit := context.AfterFunc(runCtx, stop)
			defer stop()
			defer stopOnExit()
			if isLocalFileTool(req.Params.Name) {
				result, err := b.callLocalTool(callCtx, req.Params.Name, args)
				if err != nil {
					payload := map[string]any{"error": err.Error()}
					text, _ := json.Marshal(payload)
					return &mcp.CallToolResult{
						Content:           []mcp.Content{&mcp.TextContent{Text: string(text)}},
						StructuredContent: payload, IsError: true,
					}, nil, nil
				}
				return nil, result, nil
			}
			result, err := upstream.CallTool(callCtx, &mcp.CallToolParams{
				Name: req.Params.Name, Arguments: req.Params.Arguments,
				Meta: req.Params.Meta, InputResponses: req.Params.InputResponses, RequestState: req.Params.RequestState,
			})
			if err != nil {
				return nil, nil, fmt.Errorf("daemon MCP tool %s: %w", req.Params.Name, err)
			}
			if req.Params.Name == "serial_watch_add" && !result.IsError {
				startEvents()
			}
			return result, nil, nil
		})
	}
	return server.Run(runCtx, connectedTransport{conn})
}

// connectedTransport lets the SDK own a connection that is also used for the
// en7523ctl-specific watch notifications.
type connectedTransport struct{ mcp.Connection }

func (t connectedTransport) Connect(context.Context) (mcp.Connection, error) {
	return t.Connection, nil
}

// headerTransport adds only application headers. Version negotiation, session
// headers, JSON/SSE decoding and cancellation belong to StreamableClientTransport.
type headerTransport struct {
	base  http.RoundTripper
	token string
	owner string
}

func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	copy := req.Clone(req.Context())
	copy.Header.Set("X-En7523ctl-MCP-Client", t.owner)
	if t.token != "" {
		copy.Header.Set("Authorization", "Bearer "+t.token)
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(copy)
}

type boundedWriter struct {
	io.Writer
	max int
}

func (w *boundedWriter) Write(p []byte) (int, error) {
	if len(p) > w.max+1 { // SDK writes a JSON-RPC frame and its terminating newline.
		return 0, fmt.Errorf("MCP stdio response exceeds %d bytes", w.max)
	}
	return w.Writer.Write(p)
}

func (*boundedWriter) Close() error { return nil }

func isLocalFileTool(name string) bool {
	switch name {
	case "serial_xmodem_send_file", "serial_xmodem_receive_file", "serial_ymodem_send_file", "serial_ymodem_receive_file":
		return true
	}
	return false
}

func (b *Bridge) callLocalTool(ctx context.Context, name string, args map[string]any) (map[string]any, error) {
	port, _ := args["port"].(string)
	if port == "" {
		return nil, errors.New("port is required")
	}
	switch name {
	case "serial_xmodem_send_file", "serial_ymodem_send_file":
		file, _ := args["path"].(string)
		if file == "" {
			return nil, errors.New("path is required")
		}
		protocol := "xmodem"
		if name == "serial_ymodem_send_file" {
			protocol = "ymodem"
		}
		remote, _ := args["filename"].(string)
		oneK, _ := args["one_k"].(bool)
		if err := b.Client.SendFile(ctx, port, file, protocol, remote, oneK, nil); err != nil {
			return nil, err
		}
		result := map[string]any{"protocol": protocol, "path": file, "sent": true}
		if protocol == "xmodem" {
			result["one_k"] = oneK
		} else {
			result["filename"] = remote
		}
		return result, nil
	case "serial_xmodem_receive_file", "serial_ymodem_receive_file":
		protocol := "xmodem"
		dst, _ := args["path"].(string)
		if name == "serial_ymodem_receive_file" {
			protocol = "ymodem"
			dst, _ = args["dir"].(string)
			if dst == "" {
				dst = "."
			}
		}
		local, n, err := b.Client.ReceiveFile(ctx, port, protocol, dst)
		if err != nil {
			return nil, err
		}
		return map[string]any{"protocol": protocol, "path": local, "bytes": n}, nil
	}
	return nil, fmt.Errorf("unknown local file tool %q", name)
}

type watchEventsResponse struct {
	Events     []map[string]any `json:"events"`
	NextCursor string           `json:"next_cursor"`
}

func (b *Bridge) eventPump(ctx context.Context, conn mcp.Connection) {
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
		httpClient := b.Client.HTTP
		if httpClient == nil {
			httpClient = http.DefaultClient
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			if !eventRetry(ctx) {
				return
			}
			continue
		}
		var envelope watchEventsResponse
		if resp.StatusCode/100 == 2 {
			err = json.NewDecoder(io.LimitReader(resp.Body, int64(b.MaxMessageBytes))).Decode(&envelope)
		}
		resp.Body.Close()
		if err != nil || resp.StatusCode/100 != 2 {
			if resp.StatusCode == http.StatusNotFound || !eventRetry(ctx) {
				return
			}
			continue
		}
		if next, err := strconv.ParseUint(envelope.NextCursor, 10, 64); err == nil {
			cursor = next
		}
		for _, event := range envelope.Events {
			params, err := json.Marshal(event)
			if err != nil {
				continue
			}
			if err := conn.Write(ctx, &jsonrpc.Request{Method: "notifications/en7523ctl/serial_match", Params: params}); err != nil {
				return
			}
		}
	}
}

func eventRetry(ctx context.Context) bool {
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
