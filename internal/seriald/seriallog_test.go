package seriald

import (
	"os"
	"path/filepath"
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
