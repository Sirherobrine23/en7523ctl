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

func TestTFTPDefaultsStartWithTheDaemon(t *testing.T) {
	cfg := Default()
	cfg.Normalize()
	if !cfg.TFTP.EnabledOrDefault() {
		t.Fatal("the TFTP server should start with the daemon by default")
	}
	if cfg.TFTP.ExplicitlyEnabled() {
		t.Fatal("an implicit start must not be reported as explicit")
	}

	disabled := false
	cfg.TFTP.Enabled = &disabled
	if cfg.TFTP.EnabledOrDefault() {
		t.Fatal(`"enabled": false must keep the TFTP server off`)
	}

	enabled := true
	cfg.TFTP.Enabled = &enabled
	if !cfg.TFTP.ExplicitlyEnabled() {
		t.Fatal(`"enabled": true must be reported as explicit`)
	}
}

func TestWebDefaults(t *testing.T) {
	cfg := Config{}
	cfg.Normalize()
	if got, want := cfg.Web.Listen, "127.0.0.1:8080"; got != want {
		t.Fatalf("web.listen=%q want=%q", got, want)
	}
	if got, want := cfg.Web.MCP.Path, "/mcp"; got != want {
		t.Fatalf("web.mcp.path=%q want=%q", got, want)
	}
	if cfg.Web.Enabled || cfg.Web.MCP.Enabled {
		t.Fatal("web and MCP should remain opt-in in Default/Normalize")
	}
}
