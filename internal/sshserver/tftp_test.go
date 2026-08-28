package sshserver

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/tftpd"
)

func TestExecuteTFTPWithoutServer(t *testing.T) {
	var out bytes.Buffer
	server := &Server{}
	if status := server.executeTFTP(&out, []string{"tftp"}); status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if !strings.Contains(out.String(), "not running") {
		t.Fatalf("output = %q", out.String())
	}
}

func newTestTFTP(t *testing.T, root string) *tftpd.Server {
	t.Helper()
	server, err := tftpd.New(config.TFTPConfig{
		Listen:    "127.0.0.1:0",
		Root:      root,
		Writable:  true,
		BlockSize: 1428,
		Timeout:   config.Duration{Duration: time.Second},
		Retries:   3,
	})
	if err != nil {
		t.Fatalf("tftpd.New: %v", err)
	}
	return server
}

func TestExecuteTFTPStatus(t *testing.T) {
	root := t.TempDir()
	server := &Server{}
	server.AttachTFTP(newTestTFTP(t, root))

	var out bytes.Buffer
	if status := server.executeTFTP(&out, []string{"tftp"}); status != 0 {
		t.Fatalf("status = %d, want 0", status)
	}
	text := out.String()
	for _, want := range []string{"mode=read-write", "root=", "active: none", "reads=0"} {
		if !strings.Contains(text, want) {
			t.Fatalf("output %q is missing %q", text, want)
		}
	}
}

func TestExecuteTFTPList(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "openwrt.bin"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	server := &Server{}
	server.AttachTFTP(newTestTFTP(t, root))

	var out bytes.Buffer
	if status := server.executeTFTP(&out, []string{"tftp", "ls"}); status != 0 {
		t.Fatalf("status = %d, want 0", status)
	}
	if !strings.Contains(out.String(), "openwrt.bin") || !strings.Contains(out.String(), "2.00 KiB") {
		t.Fatalf("output = %q", out.String())
	}

	out.Reset()
	if status := server.executeTFTP(&out, []string{"tftp", "ls", "../"}); status != 1 {
		t.Fatalf("traversal status = %d, want 1", status)
	}
}

func TestExecuteTFTPUnknownSubcommand(t *testing.T) {
	server := &Server{}
	server.AttachTFTP(newTestTFTP(t, t.TempDir()))
	var out bytes.Buffer
	if status := server.executeTFTP(&out, []string{"tftp", "bogus"}); status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
}

func TestFormatBytesAndProgress(t *testing.T) {
	if got := formatBytes(1536); got != "1.50 KiB" {
		t.Fatalf("formatBytes = %q", got)
	}
	if got := formatProgress(512, 1024); got != "512 B/1.00 KiB (50%)" {
		t.Fatalf("formatProgress = %q", got)
	}
	if got := formatProgress(512, 0); got != "512 B" {
		t.Fatalf("formatProgress without total = %q", got)
	}
	if got := formatRate(1<<20, time.Second); got != "1.00 MiB/s" {
		t.Fatalf("formatRate = %q", got)
	}
}

func TestShellCompletionIncludesTFTP(t *testing.T) {
	if !slices.Contains(shellCommands, "tftp") {
		t.Fatal("tftp is missing from the shell command list")
	}
	result := completeContextToken(newCompletionContext("tftp "), tftpCommands, true)
	if !slices.Contains(result.Candidates, "status") || !slices.Contains(result.Candidates, "ls") {
		t.Fatalf("candidates = %v", result.Candidates)
	}
}
