package webserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/seriald"
)

func mcpTestServer(t *testing.T) *Server {
	t.Helper()
	s, err := New(config.WebConfig{MCP: config.MCPConfig{Enabled: true}}, &seriald.Hub{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestMCPSDKClientVersions(t *testing.T) {
	for _, version := range mcp.SupportedProtocolVersions() {
		t.Run(version, func(t *testing.T) {
			s := mcpTestServer(t)
			s.cfg.Enabled = true
			httpServer := httptest.NewServer(s.handler())
			defer httpServer.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
			session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
				Endpoint: httpServer.URL + s.cfg.MCP.Path, DisableStandaloneSSE: true,
			}, &mcp.ClientSessionOptions{ProtocolVersion: version})
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			if got := session.InitializeResult().ProtocolVersion; got != version {
				t.Fatalf("negotiated %q, want %q", got, version)
			}
			tools, err := session.ListTools(ctx, nil)
			if err != nil || len(tools.Tools) != len(s.mcpTools()) {
				t.Fatalf("tools/list: result=%+v err=%v", tools, err)
			}
			result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "serial_list_ports"})
			if err != nil || result.IsError || result.StructuredContent == nil || len(result.Content) == 0 {
				t.Fatalf("tools/call: result=%+v err=%v", result, err)
			}
		})
	}
}

func TestMCPModernRejectsHeaderMismatch(t *testing.T) {
	handler := mcpTestServer(t).newMCPHandler()
	for _, tc := range []struct{ name, bodyVersion, method string }{
		{"method", "2026-07-28", "tools/call"},
		{"version", "2026-01-01", "tools/list"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"` + tc.bodyVersion + `","io.modelcontextprotocol/clientCapabilities":{}}}}`
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("MCP-Protocol-Version", "2026-07-28")
			req.Header.Set("Mcp-Method", tc.method)
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)
			if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "-32020") {
				t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestMCPSDKValidatesArguments(t *testing.T) {
	s := mcpTestServer(t)
	httpServer := httptest.NewServer(s.newMCPHandler())
	defer httpServer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: httpServer.URL, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	for _, args := range []map[string]any{
		{}, {"port": 42}, {"port": "uart0", "unexpected": true}, {"port": "uart0", "count": -1},
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "serial_read_exact", Arguments: args})
		if err != nil || !result.IsError || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "validating") {
			t.Fatalf("args=%v: result=%+v err=%v", args, result, err)
		}
	}
	if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "unknown_tool"}); err == nil {
		t.Fatal("unknown tool should return a protocol error")
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "serial_port_status", Arguments: map[string]any{"port": "missing"}})
	if err != nil || !result.IsError || result.StructuredContent == nil {
		t.Fatalf("operation error must remain a tool result: result=%+v err=%v", result, err)
	}
}

func TestMCPAuthAndTransportMethods(t *testing.T) {
	s := mcpTestServer(t)
	s.cfg.Token = "secret"
	handler := s.auth(s.newMCPHandler().ServeHTTP)
	for _, method := range []string{http.MethodGet, http.MethodDelete, http.MethodPost} {
		rr := httptest.NewRecorder()
		handler(rr, httptest.NewRequest(method, "/mcp", nil))
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s: status=%d", method, rr.Code)
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		req := httptest.NewRequest(method, "/mcp", nil)
		req.Header.Set("Authorization", "Bearer secret")
		rr := httptest.NewRecorder()
		handler(rr, req)
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("stateless %s: status=%d", method, rr.Code)
		}
	}
}

func TestMCPWatchOwnerFromSDKRequestHeaders(t *testing.T) {
	s := mcpTestServer(t)
	s.watches.watches["ours"] = &serialWatch{owner: "client-a", spec: serialWatchSpec{ID: "ours"}}
	s.watches.watches["theirs"] = &serialWatch{owner: "client-b", spec: serialWatchSpec{ID: "theirs"}}
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"serial_watch_list","arguments":{},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "serial_watch_list")
	req.Header.Set("X-En7523ctl-MCP-Client", "client-a")
	rr := httptest.NewRecorder()
	s.newMCPHandler().ServeHTTP(rr, req)
	var response struct {
		Result struct {
			Structured struct {
				Watches []serialWatchSpec `json:"watches"`
			} `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if rr.Code != http.StatusOK || len(response.Result.Structured.Watches) != 1 || response.Result.Structured.Watches[0].ID != "ours" {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestToolWriteDataLineEnding(t *testing.T) {
	got, err := toolWriteData(map[string]any{"text": "help", "line_ending": "cr"})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "help\r" {
		t.Fatalf("got %q want %q", got, "help\\r")
	}
}

func TestMCPToolsIncludeTransfersWatchesAndTFTP(t *testing.T) {
	s := mcpTestServer(t)
	want := map[string]bool{
		"serial_watch_add": false, "serial_watch_poll": false,
		"serial_xmodem_send": false, "serial_xmodem_send_file": false,
		"serial_ymodem_receive_file": false, "serial_log_tail": false,
		"tftp_status": false, "tftp_find": false,
	}
	for _, tool := range s.mcpTools() {
		if _, ok := want[tool.Name]; ok {
			want[tool.Name] = true
		}
	}
	for name, found := range want {
		if !found {
			t.Errorf("missing MCP tool %s", name)
		}
	}
}
