package mcpstdio

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/daemonclient"
)

func testUpstream() *mcp.Server {
	return mcp.NewServer(&mcp.Implementation{Name: "daemon", Version: "1"}, &mcp.ServerOptions{
		PageSize: 1, Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
}

func testTool(name string, required ...string) *mcp.Tool {
	return &mcp.Tool{Name: name, InputSchema: map[string]any{
		"type": "object", "properties": map[string]any{
			"port": map[string]any{"type": "string"}, "path": map[string]any{"type": "string"},
			"one_k": map[string]any{"type": "boolean"},
		}, "required": required, "additionalProperties": false,
	}}
}

func startTestBridge(t *testing.T, server *mcp.Server, jsonResponse bool, version string, extra http.Handler, matches chan *jsonrpc.Request) *mcp.ClientSession {
	t.Helper()
	sdkHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: jsonResponse, PropagateRequestCancellation: true,
	})
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" || ((r.URL.Path == "/custom-mcp" || r.URL.Path == "/api/mcp/events") && r.Header.Get("X-En7523ctl-MCP-Client") != "bridge-test") {
			t.Errorf("missing authorization/watch owner: %v", r.Header)
		}
		if r.URL.Path == "/custom-mcp" {
			sdkHandler.ServeHTTP(w, r)
		} else if extra != nil {
			extra.ServeHTTP(w, r)
		} else {
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(httpServer.Close)
	client, _ := daemonclient.New(httpServer.URL, "secret")
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	bridge := &Bridge{Client: client, Path: "/custom-mcp", ClientID: "bridge-test", Stdin: stdinR, Stdout: stdoutW, Stderr: io.Discard}
	done := make(chan error, 1)
	go func() { done <- bridge.Serve(ctx) }()
	local := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	var transport mcp.Transport = &mcp.IOTransport{Reader: stdoutR, Writer: stdinW}
	if matches != nil {
		transport = captureTransport{Transport: transport, matches: matches}
	}
	session, err := local.Connect(ctx, transport, &mcp.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		cancel()
		stdinR.Close()
		stdoutW.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		session.Close()
		cancel()
		stdinR.Close()
		stdoutW.Close()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("bridge shutdown: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Error("bridge did not shut down")
		}
	})
	return session
}

func TestBridgeSDKRoundTrip(t *testing.T) {
	for _, jsonResponse := range []bool{true, false} {
		for _, version := range []string{"2026-07-28", "2025-11-25"} {
			t.Run(version+"/json="+map[bool]string{true: "true", false: "false"}[jsonResponse], func(t *testing.T) {
				server := testUpstream()
				for _, name := range []string{"serial_read", "serial_tail"} {
					mcp.AddTool(server, testTool(name, "port"), func(_ context.Context, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
						return nil, map[string]any{"port": args["port"], "next_cursor": "9007199254740993"}, nil
					})
				}
				session := startTestBridge(t, server, jsonResponse, version, nil, nil)
				ctx := context.Background()
				tools, err := session.ListTools(ctx, nil)
				if err != nil || len(tools.Tools) != 2 {
					t.Fatalf("paginated daemon tools: result=%+v err=%v", tools, err)
				}
				if session.InitializeResult().ProtocolVersion != version {
					t.Fatalf("local version=%s", session.InitializeResult().ProtocolVersion)
				}
				result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "serial_read", Arguments: map[string]any{"port": "uart0"}})
				if err != nil || result.IsError || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "9007199254740993") {
					t.Fatalf("tools/call: result=%+v err=%v", result, err)
				}
				invalid, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "serial_read", Arguments: map[string]any{"port": 42}})
				if err != nil || !invalid.IsError {
					t.Fatalf("schema validation: result=%+v err=%v", invalid, err)
				}
			})
		}
	}
}

func TestBridgeCancellationAndConcurrentCalls(t *testing.T) {
	server := testUpstream()
	started, canceled := make(chan struct{}), make(chan struct{})
	mcp.AddTool(server, testTool("serial_expect"), func(ctx context.Context, _ *mcp.CallToolRequest, _ map[string]any) (*mcp.CallToolResult, any, error) {
		close(started)
		<-ctx.Done()
		close(canceled)
		return nil, nil, ctx.Err()
	})
	mcp.AddTool(server, testTool("serial_tail"), func(context.Context, *mcp.CallToolRequest, map[string]any) (*mcp.CallToolResult, any, error) {
		return nil, map[string]any{"data": "ready"}, nil
	})
	session := startTestBridge(t, server, true, "2025-11-25", nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "serial_expect"}); done <- err }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("long-running daemon tool did not start")
	}
	quickCtx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if _, err := session.CallTool(quickCtx, &mcp.CallToolParams{Name: "serial_tail"}); err != nil {
		t.Fatalf("long-running tool blocked concurrent call: %v", err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("call cancellation: %v", err)
	}
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("stdio cancellation did not reach daemon tool")
	}
}

func TestBridgeLocalXModemSendFileUsesProcessPWD(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "firmware.bin"), []byte("firmware-from-pwd"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	server := testUpstream()
	mcp.AddTool(server, testTool("serial_xmodem_send_file", "port", "path"), func(context.Context, *mcp.CallToolRequest, map[string]any) (*mcp.CallToolResult, any, error) {
		t.Error("local file tool was called on daemon MCP")
		return nil, nil, errors.New("local only")
	})
	uploaded := make(chan string, 1)
	extra := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ports/uart0/transfer/send" {
			t.Errorf("path=%q", r.URL.Path)
		}
		if r.URL.Query().Get("one_k") != "1" {
			t.Errorf("XMODEM-1K option missing: %s", r.URL.RawQuery)
		}
		body, _ := io.ReadAll(r.Body)
		uploaded <- string(body)
		w.Header().Set("Content-Type", "application/x-ndjson")
		io.WriteString(w, `{"type":"done","bytes":17,"filename":"firmware.bin"}`+"\n")
	})
	session := startTestBridge(t, server, true, "2026-07-28", extra, nil)
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "serial_xmodem_send_file", Arguments: map[string]any{"port": "uart0", "path": "./firmware.bin", "one_k": true},
	})
	if err != nil || result.IsError {
		t.Fatalf("local transfer: result=%+v err=%v", result, err)
	}
	if got := <-uploaded; got != "firmware-from-pwd" {
		t.Fatalf("uploaded=%q", got)
	}
}

type captureTransport struct {
	mcp.Transport
	matches chan *jsonrpc.Request
}

func (t captureTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.Transport.Connect(ctx)
	return captureConnection{Connection: conn, matches: t.matches}, err
}

type captureConnection struct {
	mcp.Connection
	matches chan *jsonrpc.Request
}

func (c captureConnection) Read(ctx context.Context) (jsonrpc.Message, error) {
	for {
		msg, err := c.Connection.Read(ctx)
		if req, ok := msg.(*jsonrpc.Request); ok && req.Method == "notifications/en7523ctl/serial_match" {
			c.matches <- req
			continue
		}
		return msg, err
	}
}

func TestBridgeWatchNotification(t *testing.T) {
	server := testUpstream()
	mcp.AddTool(server, testTool("serial_watch_add"), func(context.Context, *mcp.CallToolRequest, map[string]any) (*mcp.CallToolResult, any, error) {
		return nil, map[string]any{"watch": map[string]any{"id": "watch-1"}}, nil
	})
	var once sync.Once
	extra := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/mcp/events" {
			t.Errorf("path=%q", r.URL.Path)
		}
		first := false
		once.Do(func() { first = true })
		if !first {
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"events":[{"event_id":"1","watch_id":"watch-1","data":"U-Boot>"}],"next_cursor":"1"}`)
	})
	matches := make(chan *jsonrpc.Request, 1)
	session := startTestBridge(t, server, true, "2026-07-28", extra, matches)
	if result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "serial_watch_add"}); err != nil || result.IsError {
		t.Fatalf("watch add: result=%+v err=%v", result, err)
	}
	select {
	case req := <-matches:
		var event map[string]any
		if err := json.Unmarshal(req.Params, &event); err != nil || event["watch_id"] != "watch-1" {
			t.Fatalf("notification params=%s err=%v", req.Params, err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("watch notification was not forwarded over SDK stdio connection")
	}
}
