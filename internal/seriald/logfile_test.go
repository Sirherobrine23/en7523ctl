package seriald

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
)

func TestFormatLogFile(t *testing.T) {
	now := time.Date(2026, time.June, 29, 15, 6, 7, 0, time.Local)
	port := config.SerialPort{Name: "en7523", Baud: 115200}

	got := formatLogFile(
		"{hh}-{mm}_{dd}-{MM}-{yyyy}_{name}_{device}_{baud}.log",
		now,
		port,
		"MikroTik E60iUGS (hEX S 2025)",
	)
	want := "15-06_29-06-2026_en7523_MikroTik_E60iUGS__hEX_S_2025__115200.log"
	if got != want {
		t.Fatalf("formatLogFile() = %q, want %q", got, want)
	}
}

func TestBootSplitUsesUbootModelAndPreservesEarlyBoot(t *testing.T) {
	dir := t.TempDir()
	p := newTestManagedPort(dir, true)
	initialAt := time.Date(2026, 6, 29, 14, 59, 0, 0, time.Local)
	bootAt := time.Date(2026, 6, 29, 15, 6, 0, 0, time.Local)

	writer, err := newBootLogWriter(p, "/dev/ttyUSB0", initialAt)
	if err != nil {
		t.Fatal(err)
	}
	oldPath := writer.path

	if err := writer.writeAt([]byte("old boot output\nSecure key does not "), bootAt); err != nil {
		t.Fatal(err)
	}
	if err := writer.writeAt([]byte("exist\n\nEN7523DRAMC V0.5\ndram_type = 5, speed = 1866\n"), bootAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := writer.writeAt([]byte("\nU-Boot 2026.01-OpenWrt-r35153 (Jun 28 2026)\n\nCPU: Airoha EN7523\nModel: MikroTik E60iUGS (hEX S 2025)\nDRAM: 512 MiB\n"), bootAt.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	oldData, err := os.ReadFile(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(oldData), "old boot output\n"; got != want {
		t.Fatalf("old log = %q, want %q", got, want)
	}

	newPath := p.Status().LogFile
	if newPath == oldPath {
		t.Fatalf("log was not split: %q", newPath)
	}
	wantBase := "15-06_29-06-2026_en7523_MikroTik_E60iUGS__hEX_S_2025_.log"
	if got := filepath.Base(newPath); got != wantBase {
		t.Fatalf("new log basename = %q, want %q", got, wantBase)
	}
	newData, err := os.ReadFile(newPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(newData)
	if !strings.HasPrefix(got, "Secure key does not exist\n\nEN7523DRAMC V0.5") {
		t.Fatalf("new log does not start at reboot marker:\n%s", got)
	}
	for _, expected := range []string{
		"dram_type = 5, speed = 1866",
		"U-Boot 2026.01-OpenWrt-r35153",
		"Model: MikroTik E60iUGS (hEX S 2025)",
		"DRAM: 512 MiB",
	} {
		if !strings.Contains(got, expected) {
			t.Fatalf("new log is missing %q:\n%s", expected, got)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected old and new logs only, found %d", len(entries))
	}
}

func TestBootModelWaitsForCompleteLineAcrossChunks(t *testing.T) {
	dir := t.TempDir()
	p := newTestManagedPort(dir, true)
	now := time.Date(2026, 6, 29, 15, 30, 0, 0, time.Local)

	writer, err := newBootLogWriter(p, "/dev/ttyUSB0", now)
	if err != nil {
		t.Fatal(err)
	}

	if err := writer.writeAt([]byte("Secure key does not exist\nU-Boot 2026.01\nModel: MikroTik"), now); err != nil {
		t.Fatal(err)
	}
	if !writer.pendingBoot {
		t.Fatalf("boot log finished before complete Model line, model=%q", writer.model)
	}

	if err := writer.writeAt([]byte(" E60iUGS (hEX S 2025)\nDRAM: 512 MiB\n"), now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	got := filepath.Base(p.Status().LogFile)
	want := "15-30_29-06-2026_en7523_MikroTik_E60iUGS__hEX_S_2025_.log"
	if got != want {
		t.Fatalf("log basename = %q, want %q", got, want)
	}
}

func TestAlreadyStartedUbootRenamesPhysicalLogToModel(t *testing.T) {
	dir := t.TempDir()
	p := newTestManagedPort(dir, true)
	now := time.Date(2026, 6, 29, 16, 20, 0, 0, time.Local)

	writer, err := newBootLogWriter(p, "/dev/serial/by-id/usb-1a86_USB_Serial-if00-port0", now)
	if err != nil {
		t.Fatal(err)
	}
	physicalPath := writer.path
	input := "daemon attached after ROM stage\n" +
		"U-Boot 2026.01-OpenWrt-r35153\n" +
		"CPU: Airoha EN7523\n" +
		"Model: MikroTik E60iUGS (hEX S 2025)\n" +
		"DRAM: 512 MiB\nLinux loading now with enough trailing output for the marker lookbehind\n"
	if err := writer.writeAt([]byte(input), now); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	modelPath := p.Status().LogFile
	if modelPath == physicalPath {
		t.Fatalf("physical log path was not updated: %q", modelPath)
	}
	if !strings.Contains(filepath.Base(modelPath), "MikroTik_E60iUGS__hEX_S_2025_") {
		t.Fatalf("model was not used in {device}: %q", filepath.Base(modelPath))
	}
	if _, err := os.Stat(physicalPath); !os.IsNotExist(err) {
		t.Fatalf("old physical log should have been renamed, stat error: %v", err)
	}
	data, err := os.ReadFile(modelPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != input {
		t.Fatalf("renamed log lost data:\ngot:  %q\nwant: %q", data, input)
	}
}

func TestIncompleteBootIsFlushedUsingPhysicalDevice(t *testing.T) {
	dir := t.TempDir()
	p := newTestManagedPort(dir, true)
	now := time.Date(2026, 6, 29, 17, 0, 0, 0, time.Local)

	writer, err := newBootLogWriter(p, "/dev/ttyUSB7", now)
	if err != nil {
		t.Fatal(err)
	}
	oldPath := writer.path
	if err := writer.writeAt([]byte("old\nEN7523DRAMC V0.5\npartial boot without U-Boot model\n"), now); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	if got := string(mustReadFile(t, oldPath)); got != "old\n" {
		t.Fatalf("old log = %q, want old prefix only", got)
	}
	newPath := p.Status().LogFile
	if !strings.Contains(filepath.Base(newPath), "ttyUSB7") {
		t.Fatalf("fallback log does not use physical device: %q", newPath)
	}
	if got := string(mustReadFile(t, newPath)); got != "EN7523DRAMC V0.5\npartial boot without U-Boot model\n" {
		t.Fatalf("incomplete boot was not preserved: %q", got)
	}
}

func newTestManagedPort(dir string, split bool) *ManagedPort {
	return &ManagedPort{
		cfg: config.SerialPort{
			Name:             "en7523",
			Baud:             115200,
			LogFile:          "{hh}-{mm}_{dd}-{MM}-{yyyy}_en7523_{device}.log",
			SplitLogOnReboot: split,
		},
		logDir: dir,
		ring:   NewByteRing(4096),
		subs:   make(map[chan []byte]struct{}),
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
