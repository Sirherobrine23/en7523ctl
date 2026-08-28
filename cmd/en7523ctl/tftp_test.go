package main

import (
	"testing"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
)

func TestTFTPRunsWithDaemon(t *testing.T) {
	enabled, disabled := true, false
	tests := []struct {
		name    string
		cfg     config.TFTPConfig
		force   bool
		disable bool
		want    bool
	}{
		{name: "default starts with the daemon", want: true},
		{name: "explicitly enabled", cfg: config.TFTPConfig{Enabled: &enabled}, want: true},
		{name: "explicitly disabled", cfg: config.TFTPConfig{Enabled: &disabled}, want: false},
		{name: "flag overrides a disabled configuration", cfg: config.TFTPConfig{Enabled: &disabled}, force: true, want: true},
		{name: "no-tftp wins over the configuration", cfg: config.TFTPConfig{Enabled: &enabled}, disable: true, want: false},
		{name: "no-tftp wins over the flag", force: true, disable: true, want: false},
	}
	for _, test := range tests {
		if got := tftpRunsWithDaemon(test.cfg, test.force, test.disable); got != test.want {
			t.Errorf("%s: got %v, want %v", test.name, got, test.want)
		}
	}
}
