package webserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
)

func TestMCPModernToolsList(t *testing.T) {
	s := &Server{cfg: config.WebConfig{MCP: config.MCPConfig{MaxReadBytes: 65536}}}
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`))
	req.Header.Set("MCP-Protocol-Version", mcpModernVersion)
	req.Header.Set("Mcp-Method", "tools/list")
	rr := httptest.NewRecorder()
	s.handleMCP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var response struct {
		Result struct {
			ResultType string           `json:"resultType"`
			Tools      []toolDefinition `json:"tools"`
			Meta       map[string]any   `json:"_meta"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Result.ResultType != "complete" || len(response.Result.Tools) < 6 {
		t.Fatalf("unexpected tools/list result: %+v", response.Result)
	}
	if response.Result.Meta["io.modelcontextprotocol/serverInfo"] == nil {
		t.Fatalf("missing server info metadata: %+v", response.Result.Meta)
	}
}

func TestMCPModernRejectsHeaderMismatch(t *testing.T) {
	s := &Server{cfg: config.WebConfig{MCP: config.MCPConfig{MaxReadBytes: 65536}}}
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`))
	req.Header.Set("MCP-Protocol-Version", mcpModernVersion)
	req.Header.Set("Mcp-Method", "tools/call")
	rr := httptest.NewRecorder()
	s.handleMCP(rr, req)
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "-32020") {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestMCPModernRejectsBodyVersionMismatch(t *testing.T) {
	s := &Server{cfg: config.WebConfig{MCP: config.MCPConfig{MaxReadBytes: 65536}}}
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-01-01","io.modelcontextprotocol/clientCapabilities":{}}}}`))
	req.Header.Set("MCP-Protocol-Version", mcpModernVersion)
	req.Header.Set("Mcp-Method", "tools/list")
	rr := httptest.NewRecorder()
	s.handleMCP(rr, req)
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "-32020") {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestMCPLegacyInitialize(t *testing.T) {
	s := &Server{cfg: config.WebConfig{MCP: config.MCPConfig{MaxReadBytes: 65536}}}
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`))
	rr := httptest.NewRecorder()
	s.handleMCP(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), mcpLegacyVersion) {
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
	s := &Server{cfg: config.WebConfig{MCP: config.MCPConfig{MaxReadBytes: 65536}}, watches: newWatchManager()}
	tools := s.mcpTools()
	want := map[string]bool{
		"serial_watch_add":           false,
		"serial_watch_poll":          false,
		"serial_xmodem_send":         false,
		"serial_xmodem_send_file":    false,
		"serial_ymodem_receive_file": false,
		"serial_log_tail":            false,
		"tftp_status":                false,
		"tftp_find":                  false,
	}
	for _, tool := range tools {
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
