package config

import "testing"

func TestNormalizeUsesSubfolderLogDefaults(t *testing.T) {
	cfg := Config{Daemon: DaemonConfig{Ports: []SerialPort{{Name: "en7523", Device: "/dev/ttyUSB0"}}}}
	cfg.Normalize()

	if got, want := cfg.Daemon.UnifiedGlobalLogFile, "global/serial_global.log"; got != want {
		t.Fatalf("unified_global_log_file = %q, want %q", got, want)
	}
	port := cfg.Daemon.Ports[0]
	if got, want := port.LogFile, "{name}/boots/{yyyy}/{MM}/{dd}/{hh}-{mm}-{ss}_{unix}.log"; got != want {
		t.Fatalf("log_file = %q, want %q", got, want)
	}
	if got, want := port.GlobalLogFile, "{name}/global/serial.log"; got != want {
		t.Fatalf("global_log_file = %q, want %q", got, want)
	}
}
