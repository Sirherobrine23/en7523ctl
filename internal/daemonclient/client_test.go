package daemonclient

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/modemcmd"
)

func TestNormalizeHost(t *testing.T) {
	tests := map[string]string{
		"":                       "http://127.0.0.1:8080",
		"127.0.0.1:9000":         "http://127.0.0.1:9000",
		"http://localhost:8080/": "http://localhost:8080",
		"0.0.0.0:8080":           "http://127.0.0.1:8080",
		"http://[::]:8081":       "http://127.0.0.1:8081",
	}
	for input, want := range tests {
		got, err := NormalizeHost(input)
		if err != nil {
			t.Fatalf("NormalizeHost(%q): %v", input, err)
		}
		if got != want {
			t.Fatalf("NormalizeHost(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestSendFileExpandsCommandsBeforeUpload(t *testing.T) {
	file := filepath.Join(t.TempDir(), "image.bin")
	data := make([]byte, 0x1abc)
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if query.Get("pre_send") != "xmdm a1000000 1abc" || query.Get("post_send") != "echo image.bin remote.bin 6844" {
			t.Errorf("command query = %v", query)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || len(body) != len(data) {
			t.Errorf("upload size = %d, error = %v", len(body), err)
		}
		_, _ = io.WriteString(w, "{\"type\":\"done\",\"bytes\":6844}\n")
	}))
	defer server.Close()
	client, err := New(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	commands := modemcmd.Commands{PreSend: "xmdm a1000000 {fileSizeHex}", PostSend: "echo {fileName} {remoteName} {fileSize}"}
	if err := client.SendFileWithCommands(context.Background(), "uart0", file, "ymodem", "remote.bin", false, commands, nil); err != nil {
		t.Fatal(err)
	}
}

func TestSendFileUsesClientWorkingDirectory(t *testing.T) {
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })
	want := []byte("firmware-from-client-pwd")
	if err := os.WriteFile("firmware.bin", want, 0o644); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ports/uart0/transfer/send" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if got := r.URL.Query().Get("protocol"); got != "xmodem" {
			t.Errorf("protocol = %q", got)
		}
		if got := r.URL.Query().Get("one_k"); got != "1" {
			t.Errorf("one_k = %q", got)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if string(body) != string(want) {
			t.Errorf("body = %q, want %q", body, want)
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"type":"progress","bytes":24,"total":24}`+"\n")
		_, _ = io.WriteString(w, `{"type":"done","bytes":24,"filename":"firmware.bin"}`+"\n")
	}))
	defer server.Close()

	client, err := New(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SendFile(context.Background(), "uart0", "./firmware.bin", "xmodem", "", true, nil); err != nil {
		t.Fatal(err)
	}
}

func TestReceiveYModemWritesIntoClientDirectory(t *testing.T) {
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Transfer-Filename", "dump.bin")
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = io.WriteString(w, "dump-data")
	}))
	defer server.Close()

	client, err := New(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	path, n, err := client.ReceiveFile(context.Background(), "uart0", "ymodem", ".")
	if err != nil {
		t.Fatal(err)
	}
	if n != 9 {
		t.Fatalf("received %d bytes, want 9", n)
	}
	if path != filepath.Join(".", "dump.bin") {
		t.Fatalf("path = %q", path)
	}
	got, err := os.ReadFile("dump.bin")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "dump-data" {
		t.Fatalf("file = %q", got)
	}
}
