package seriald

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
)

func TestFormatLogFile(t *testing.T) {
	now := time.Date(2026, time.June, 29, 15, 6, 7, 0, time.Local)
	port := config.SerialPort{Name: "en7523", Baud: 115200}

	got := formatLogFile(
		"{name}/boots/{yyyy}/{MM}/{dd}/{hh}-{mm}-{ss}_{unix}_{device}_{baud}.log",
		now,
		port,
		"/dev/serial/by-id/usb-1a86_USB_Serial-if00-port0",
	)
	want := filepath.Join(
		"en7523", "boots", "2026", "06", "29",
		"15-06-07_"+strconv.FormatInt(now.Unix(), 10)+"_usb-1a86_USB_Serial-if00-port0_115200.log",
	)
	if got != want {
		t.Fatalf("formatLogFile() = %q, want %q", got, want)
	}
}

func TestBootSplitCreatesNewFileImmediatelyAndPreservesMarker(t *testing.T) {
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

	newPath := p.Status().LogFile
	if newPath == "" || newPath == oldPath {
		t.Fatalf("log was not split immediately: old=%q new=%q", oldPath, newPath)
	}
	detectedAt := bootAt.Add(time.Second)
	wantBase := detectedAt.Format("15-04-05") + "_" + strconv.FormatInt(detectedAt.Unix(), 10) + "_en7523_ttyUSB0.log"
	if got := filepath.Base(newPath); got != wantBase {
		t.Fatalf("new log basename = %q, want %q", got, wantBase)
	}

	if err := writer.writeAt([]byte("U-Boot 2026.01-OpenWrt-r35153\nModel: MikroTik E60iUGS (hEX S 2025)\n"), bootAt.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	if got := string(mustReadFile(t, oldPath)); got != "old boot output\n" {
		t.Fatalf("old log = %q, want old prefix only", got)
	}
	got := string(mustReadFile(t, newPath))
	if !strings.HasPrefix(got, "Secure key does not exist\n\nEN7523DRAMC V0.5") {
		t.Fatalf("new log does not start at reboot marker:\n%s", got)
	}
	for _, expected := range []string{
		"dram_type = 5, speed = 1866",
		"U-Boot 2026.01-OpenWrt-r35153",
		"Model: MikroTik E60iUGS (hEX S 2025)",
	} {
		if !strings.Contains(got, expected) {
			t.Fatalf("new log is missing %q:\n%s", expected, got)
		}
	}
}

func TestSecondMarkerFromSameBootDoesNotSplitAgain(t *testing.T) {
	dir := t.TempDir()
	p := newTestManagedPort(dir, true)
	now := time.Date(2026, 6, 29, 15, 30, 0, 0, time.Local)

	writer, err := newBootLogWriter(p, "/dev/ttyUSB0", now.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.writeAt([]byte("old boot\nSecure key does not exist\n"), now); err != nil {
		t.Fatal(err)
	}
	firstPath := p.Status().LogFile
	if err := writer.writeAt([]byte("EN7523DRAMC V0.5\n"), now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := p.Status().LogFile; got != firstPath {
		t.Fatalf("second marker split the same boot: first=%q second=%q", firstPath, got)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if got := string(mustReadFile(t, firstPath)); !strings.Contains(got, "EN7523DRAMC V0.5") {
		t.Fatalf("second marker was not preserved in boot log: %q", got)
	}
}

func TestLaterRebootCreatesAnotherFile(t *testing.T) {
	dir := t.TempDir()
	p := newTestManagedPort(dir, true)
	now := time.Date(2026, 6, 29, 16, 0, 0, 0, time.Local)

	writer, err := newBootLogWriter(p, "/dev/ttyUSB0", now.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.writeAt([]byte("old\nSecure key does not exist\n"), now); err != nil {
		t.Fatal(err)
	}
	firstBoot := p.Status().LogFile
	if err := writer.writeAt([]byte("EN7523DRAMC V0.5\nLinux running\n"), now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := p.Status().LogFile; got != firstBoot {
		t.Fatalf("companion DRAMC marker split the first boot: %q", got)
	}
	if err := writer.writeAt([]byte("Secure key does not exist\n"), now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	secondBoot := p.Status().LogFile
	if secondBoot == firstBoot {
		t.Fatalf("later reboot did not create another file: %q", secondBoot)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if got := string(mustReadFile(t, secondBoot)); got != "Secure key does not exist\n" {
		t.Fatalf("second boot log = %q", got)
	}
}

func TestUbootModelDoesNotRenameLog(t *testing.T) {
	dir := t.TempDir()
	p := newTestManagedPort(dir, true)
	now := time.Date(2026, 6, 29, 16, 20, 0, 0, time.Local)

	writer, err := newBootLogWriter(p, "/dev/serial/by-id/usb-1a86_USB_Serial-if00-port0", now)
	if err != nil {
		t.Fatal(err)
	}
	initialPath := writer.path
	input := "daemon attached after ROM stage\n" +
		"U-Boot 2026.01-OpenWrt-r35153\n" +
		"CPU: Airoha EN7523\n" +
		"Model: MikroTik E60iUGS (hEX S 2025)\n" +
		"DRAM: 512 MiB\n"
	if err := writer.writeAt([]byte(input), now); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	if got := p.Status().LogFile; got != initialPath {
		t.Fatalf("U-Boot model renamed the log: initial=%q final=%q", initialPath, got)
	}
	if strings.Contains(filepath.Base(initialPath), "MikroTik") {
		t.Fatalf("model unexpectedly appears in log path: %q", initialPath)
	}
	if got := string(mustReadFile(t, initialPath)); got != input {
		t.Fatalf("log data changed:\ngot:  %q\nwant: %q", got, input)
	}
}

func TestPartialRebootMarkerAcrossChunksIsPreserved(t *testing.T) {
	dir := t.TempDir()
	p := newTestManagedPort(dir, true)
	now := time.Date(2026, 6, 29, 17, 0, 0, 0, time.Local)

	writer, err := newBootLogWriter(p, "/dev/ttyUSB7", now.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	oldPath := writer.path
	if err := writer.writeAt([]byte("old\nEN7523"), now); err != nil {
		t.Fatal(err)
	}
	if err := writer.writeAt([]byte("DRAMC V0.5\nnew boot\n"), now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	if got := string(mustReadFile(t, oldPath)); got != "old\n" {
		t.Fatalf("old log = %q, want old prefix only", got)
	}
	newPath := p.Status().LogFile
	if got := string(mustReadFile(t, newPath)); got != "EN7523DRAMC V0.5\nnew boot\n" {
		t.Fatalf("new boot was not preserved: %q", got)
	}
}

func newTestManagedPort(dir string, split bool) *ManagedPort {
	return &ManagedPort{
		cfg: config.SerialPort{
			Name:             "en7523",
			Baud:             115200,
			LogFile:          "{hh}-{mm}-{ss}_{unix}_{name}_{device}.log",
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
