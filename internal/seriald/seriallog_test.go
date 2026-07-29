package seriald

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGlobalLogContainsAllBytesAcrossBootSplitsAndReconnects(t *testing.T) {
	dir := t.TempDir()
	p := newTestManagedPort(dir, true)
	p.cfg.GlobalLogFile = "{name}_global.log"

	started := time.Date(2026, 6, 29, 15, 20, 0, 0, time.Local)
	writer, err := newSerialLogWriter(p, "/dev/ttyUSB0", started)
	if err != nil {
		t.Fatal(err)
	}

	chunks := [][]byte{
		[]byte("previous boot output\n"),
		[]byte("Secure key does not exist\n\nEN7523DRAMC V0.5\n"),
		[]byte("U-Boot 2026.01-OpenWrt-r35153\nModel: MikroTik E60iUGS (hEX S 2025)\n"),
		[]byte("Linux booting...\n"),
	}
	var want []byte
	for i, chunk := range chunks {
		want = append(want, chunk...)
		if err := writer.writeAt(chunk, started.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	status := p.Status()
	if filepath.Clean(status.GlobalLogFile) == filepath.Clean(status.LogFile) {
		t.Fatalf("global and per-boot logs share the same path: %q", status.GlobalLogFile)
	}
	got, err := os.ReadFile(status.GlobalLogFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("global log lost or duplicated bytes:\ngot:  %q\nwant: %q", got, want)
	}

	// A serial reconnect reopens the same append-only global file.
	reconnected, err := newSerialLogWriter(p, "/dev/ttyUSB0", started.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	extra := []byte("after serial reconnect\n")
	if err := reconnected.writeAt(extra, started.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := reconnected.Close(); err != nil {
		t.Fatal(err)
	}
	want = append(want, extra...)
	got, err = os.ReadFile(status.GlobalLogFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("global log was not appended after reconnect:\ngot:  %q\nwant: %q", got, want)
	}
}

func TestGlobalAndPerBootLogCannotUseSamePath(t *testing.T) {
	dir := t.TempDir()
	p := newTestManagedPort(dir, true)
	p.cfg.LogFile = "same.log"
	p.cfg.GlobalLogFile = "same.log"

	_, err := newSerialLogWriter(p, "/dev/ttyUSB0", time.Now())
	if err == nil {
		t.Fatal("expected path collision error")
	}
}

func TestUnifiedGlobalLogWritesJSONLines(t *testing.T) {
	dir := t.TempDir()
	unifiedPath := filepath.Join(dir, "serial_global.log")
	unified, err := newUnifiedGlobalLog(unifiedPath, nil)
	if err != nil {
		t.Fatal(err)
	}

	p := newTestManagedPort(dir, true)
	p.cfg.GlobalLogFile = "{name}_global.log"
	p.unified = unified
	now := time.Date(2026, 7, 16, 10, 30, 0, 0, time.Local)
	device := "/dev/serial/by-id/usb-1a86_USB_Serial-if00-port0"

	writer, err := newSerialLogWriter(p, device, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.writeAt([]byte("booting\r\npartial"), now); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(unifiedPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d JSON lines, want 2:\n%s", len(lines), data)
	}

	var first, second unifiedLogRecord
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("first line is not JSON: %v\n%s", err, lines[0])
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatalf("second line is not JSON: %v\n%s", err, lines[1])
	}
	if first.Port != "en7523" ||
		first.SerialDevice != "usb-1a86_USB_Serial-if00-port0" ||
		first.Device != device ||
		first.Line != "booting" ||
		second.Line != "partial" {
		t.Fatalf("unexpected unified log records:\n%+v\n%+v", first, second)
	}
}

func TestUnifiedGlobalLogPublishesNewLines(t *testing.T) {
	dir := t.TempDir()
	unified, err := newUnifiedGlobalLog(filepath.Join(dir, "serial_global.log"), nil)
	if err != nil {
		t.Fatal(err)
	}
	updates, unsubscribe := unified.Subscribe()
	defer unsubscribe()

	now := time.Date(2026, 7, 16, 11, 0, 0, 0, time.Local)
	if err := unified.Write("en7523", "/dev/ttyUSB0", []byte("ready\n"), now); err != nil {
		t.Fatal(err)
	}

	select {
	case got := <-updates:
		var record unifiedLogRecord
		if err := json.Unmarshal(got, &record); err != nil {
			t.Fatalf("update is not JSON: %v\n%s", err, got)
		}
		if record.Port != "en7523" || record.SerialDevice != "ttyUSB0" || record.Line != "ready" {
			t.Fatalf("unexpected update: %+v", record)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for unified log update")
	}
}

func TestUnifiedGlobalLogComposeRenderer(t *testing.T) {
	dir := t.TempDir()
	unifiedPath := filepath.Join(dir, "serial_global.log")
	unified, err := newUnifiedGlobalLog(unifiedPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := unified.Write("en7523", "/dev/ttyUSB0", []byte("U-Boot\nLinux\n"), time.Now()); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	if err := copyUnifiedLogComposePath(&out, unifiedPath, 0); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		"en7523       | U-Boot\r\n",
		"en7523       | Linux\r\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("compose output missing %q:\n%s", want, got)
		}
	}
}
