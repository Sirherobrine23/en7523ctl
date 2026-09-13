package mcpstdio

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/daemonclient"
)

func TestBridgeLegacyRequest(t *testing.T) {
	var gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.URL.Path != "/mcp" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`)
	}))
	defer server.Close()

	client, err := daemonclient.New(server.URL, "secret")
	if err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	bridge := &Bridge{
		Client: client,
		Stdin:  strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/list\"}\n"),
		Stdout: &stdout,
		Stderr: io.Discard,
	}
	if err := bridge.Serve(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer secret" {
		t.Fatalf("authorization = %q", gotAuth)
	}
	if got := strings.TrimSpace(stdout.String()); got != `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}` {
		t.Fatalf("stdout = %q", got)
	}
}

func TestBridgeReconstructsModernHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("MCP-Protocol-Version"); got != "2026-07-28" {
			t.Errorf("MCP-Protocol-Version = %q", got)
		}
		if got := r.Header.Get("Mcp-Method"); got != "tools/call" {
			t.Errorf("Mcp-Method = %q", got)
		}
		if got := r.Header.Get("Mcp-Name"); got != "serial_read" {
			t.Errorf("Mcp-Name = %q", got)
		}
		io.WriteString(w, `{"jsonrpc":"2.0","id":"x","result":{"ok":true}}`)
	}))
	defer server.Close()

	client, err := daemonclient.New(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	request := `{"jsonrpc":"2.0","id":"x","method":"tools/call","params":{"name":"serial_read","arguments":{"port":"uart0"},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
	var stdout bytes.Buffer
	bridge := &Bridge{Client: client, Stdin: strings.NewReader(request + "\n"), Stdout: &stdout, Stderr: io.Discard}
	if err := bridge.Serve(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), `"id":"x"`) {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestBridgeNotificationProducesNoStdout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	client, _ := daemonclient.New(server.URL, "")
	var stdout bytes.Buffer
	bridge := &Bridge{
		Client: client,
		Stdin:  strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n"),
		Stdout: &stdout,
		Stderr: io.Discard,
	}
	if err := bridge.Serve(context.Background()); err != nil {
		t.Fatal(err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("notification wrote stdout: %q", stdout.String())
	}
}

func TestBridgeInvalidJSONReturnsParseError(t *testing.T) {
	client, _ := daemonclient.New("http://127.0.0.1:1", "")
	var stdout bytes.Buffer
	bridge := &Bridge{Client: client, Stdin: strings.NewReader("{bad}\n"), Stdout: &stdout, Stderr: io.Discard}
	if err := bridge.Serve(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), `"code":-32700`) || !strings.Contains(stdout.String(), `"id":null`) {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestBridgeLocalXModemSendFileUsesProcessPWD(t *testing.T) {
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "firmware.bin"), []byte("firmware-from-pwd"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(oldWD)

	var uploaded []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ports/uart0/transfer/send" {
			t.Fatalf("path=%q", r.URL.Path)
		}
		uploaded, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/x-ndjson")
		io.WriteString(w, `{"type":"done","bytes":17,"filename":"firmware.bin"}`+"\n")
	}))
	defer server.Close()
	client, _ := daemonclient.New(server.URL, "")
	request := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"serial_xmodem_send_file","arguments":{"port":"uart0","path":"./firmware.bin","one_k":true}}}`
	var stdout bytes.Buffer
	bridge := &Bridge{Client: client, Stdin: strings.NewReader(request + "\n"), Stdout: &stdout, Stderr: io.Discard}
	if err := bridge.Serve(context.Background()); err != nil {
		t.Fatal(err)
	}
	if string(uploaded) != "firmware-from-pwd" {
		t.Fatalf("uploaded=%q", uploaded)
	}
	if !strings.Contains(stdout.String(), `"isError":false`) {
		t.Fatalf("stdout=%s", stdout.String())
	}
}
