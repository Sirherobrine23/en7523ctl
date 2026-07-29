package seriald

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLogsAreNotCreatedForSubThresholdNoise(t *testing.T) {
	dir := t.TempDir()
	p := newTestManagedPort(dir, true)
	p.cfg.GlobalLogFile = "{name}_global.log"

	writer, err := newSerialLogWriter(p, "/dev/ttyUSB0", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.writeAt([]byte("123456789"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("sub-threshold UART noise created %d log files", len(entries))
	}
	status := p.Status()
	if status.LogFile != "" || status.GlobalLogFile != "" {
		t.Fatalf("status exposed logs that were never created: boot=%q global=%q", status.LogFile, status.GlobalLogFile)
	}
}

func TestExistingLogAcceptsSubThresholdAppend(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "existing.log")
	if err := os.WriteFile(path, []byte("before:"), 0o640); err != nil {
		t.Fatal(err)
	}

	logFile, err := newLazyLogFile(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := logFile.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if err := logFile.Close(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "before:abc" {
		t.Fatalf("existing log = %q", data)
	}
}

func TestNewlineCreatesLogsAndFlushesBufferedBytes(t *testing.T) {
	dir := t.TempDir()
	p := newTestManagedPort(dir, true)
	p.cfg.GlobalLogFile = "{name}_global.log"
	now := time.Date(2026, 6, 29, 15, 40, 0, 0, time.Local)

	writer, err := newSerialLogWriter(p, "/dev/ttyUSB0", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.writeAt([]byte("abc"), now); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dir); err != nil {
		t.Fatal(err)
	} else if len(entries) != 0 {
		t.Fatalf("logs were created before newline: %d", len(entries))
	}
	if err := writer.writeAt([]byte("\n"), now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	status := p.Status()
	for label, path := range map[string]string{
		"boot":   status.LogFile,
		"global": status.GlobalLogFile,
	} {
		if path == "" {
			t.Fatalf("%s log was not created on newline", label)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != "abc\n" {
			t.Fatalf("%s log = %q, want %q", label, data, "abc\\n")
		}
	}
}

func TestTenBytesCreateLogsAndFlushAllChunks(t *testing.T) {
	dir := t.TempDir()
	p := newTestManagedPort(dir, true)
	p.cfg.GlobalLogFile = "{name}_global.log"
	now := time.Date(2026, 6, 29, 15, 41, 0, 0, time.Local)

	writer, err := newSerialLogWriter(p, "/dev/ttyUSB0", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.writeAt([]byte("1234"), now); err != nil {
		t.Fatal(err)
	}
	if err := writer.writeAt([]byte("567890"), now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	status := p.Status()
	for _, path := range []string{status.LogFile, status.GlobalLogFile} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != "1234567890" {
			t.Fatalf("log %s = %q", filepath.Base(path), data)
		}
	}
}

func TestFreshBootUsesConfiguredPathWithoutModelRename(t *testing.T) {
	dir := t.TempDir()
	p := newTestManagedPort(dir, true)
	p.cfg.GlobalLogFile = "{name}_global.log"
	now := time.Date(2026, 6, 29, 15, 42, 0, 0, time.Local)
	physical := "/dev/ttyUSB0"
	physicalPath := p.initialLogPath(now, physical)

	writer, err := newSerialLogWriter(p, physical, now)
	if err != nil {
		t.Fatal(err)
	}
	boot := []byte("Secure key does not exist\nEN7523DRAMC V0.5\n" +
		"U-Boot 2026.01-OpenWrt-r35153\n" +
		"Model: MikroTik E60iUGS (hEX S 2025)\n")
	if err := writer.writeAt(boot, now); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	if got := p.Status().LogFile; got != physicalPath {
		t.Fatalf("fresh boot log was renamed: got=%q want=%q", got, physicalPath)
	}
	if data, err := os.ReadFile(physicalPath); err != nil {
		t.Fatal(err)
	} else if string(data) != string(boot) {
		t.Fatalf("boot log = %q, want %q", data, boot)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected only global and boot logs, found %d", len(entries))
	}
}

func TestRebootMarkerPrefixSuffixLen(t *testing.T) {
	cases := []struct {
		input string
		want  int
	}{
		{"normal output\n", 0},
		{"normal output E", 1},
		{"normal output EN7523", len("EN7523")},
		{"Secure key does not ", len("Secure key does not ")},
		{"Secure key does not exist", 0},
	}
	for _, tc := range cases {
		if got := rebootMarkerPrefixSuffixLen([]byte(tc.input)); got != tc.want {
			t.Fatalf("rebootMarkerPrefixSuffixLen(%q) = %d, want %d", tc.input, got, tc.want)
		}
	}
}

func TestConfiguredLogSubfoldersAreCreated(t *testing.T) {
	dir := t.TempDir()
	p := newTestManagedPort(dir, true)
	p.cfg.LogFile = "{name}/boots/{yyyy}/{MM}/{dd}/{hh}-{mm}-{ss}_{unix}.log"
	p.cfg.GlobalLogFile = "{name}/global/serial.log"
	now := time.Date(2026, 7, 25, 14, 32, 8, 0, time.Local)

	writer, err := newSerialLogWriter(p, "/dev/ttyUSB0", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.writeAt([]byte("booting\n"), now); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	status := p.Status()
	wantBootDir := filepath.Join(dir, "en7523", "boots", "2026", "07", "25")
	if got := filepath.Dir(status.LogFile); got != wantBootDir {
		t.Fatalf("boot log directory = %q, want %q", got, wantBootDir)
	}
	wantGlobal := filepath.Join(dir, "en7523", "global", "serial.log")
	if status.GlobalLogFile != wantGlobal {
		t.Fatalf("global log = %q, want %q", status.GlobalLogFile, wantGlobal)
	}
	for _, path := range []string{status.LogFile, status.GlobalLogFile} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("log %q was not created: %v", path, err)
		}
	}
}
