package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Config struct {
	Migration MigrationConfig `json:"migration"`
	Daemon    DaemonConfig    `json:"daemon"`
}

type MigrationConfig struct {
	RootDir                  string `json:"root_dir"`
	KernelRepository         string `json:"kernel_repository"`
	KernelRepositoryUpstream string `json:"kernel_repository_upstream"`
	MainKernel               string `json:"main_kernel"`
	BackportKernel           string `json:"backport_kernel"`
	OpenWrt                  string `json:"openwrt"`
	PatcherDir               string `json:"patcher_dir"`
	BranchPrefix             string `json:"branch_prefix"`
	PatcherSource            int    `json:"patcher_source"`
	IgnoreGeneric            bool   `json:"ignore_generic"`
	Push                     bool   `json:"push"`
	RewriteHistory           bool   `json:"rewrite_history"`
	ManualShell              bool   `json:"manual_shell"`
}

type DaemonConfig struct {
	Listen               string       `json:"listen"`
	HostKey              string       `json:"host_key"`
	AuthorizedKeys       string       `json:"authorized_keys"`
	User                 string       `json:"user"`
	LogDir               string       `json:"log_dir"`
	UnifiedGlobalLogFile string       `json:"unified_global_log_file"`
	RingBytes            int          `json:"ring_bytes"`
	ReconnectDelay       Duration     `json:"reconnect_delay"`
	Ports                []SerialPort `json:"ports"`
}

type SerialPort struct {
	Name             string   `json:"name"`
	Device           string   `json:"device"`
	Baud             int      `json:"baud"`
	DataBits         int      `json:"data_bits"`
	Parity           string   `json:"parity"`
	StopBits         int      `json:"stop_bits"`
	ReadOnly         bool     `json:"read_only"`
	LogFile          string   `json:"log_file"`
	GlobalLogFile    string   `json:"global_log_file"`
	SplitLogOnReboot bool     `json:"reboot_split"`
	ReadTimeout      Duration `json:"read_timeout"`
}

type Duration struct {
	time.Duration
}

func (d *Duration) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		v, err := time.ParseDuration(text)
		if err != nil {
			return err
		}
		d.Duration = v
		return nil
	}
	var ns int64
	if err := json.Unmarshal(data, &ns); err != nil {
		return fmt.Errorf("duration must be a string or nanoseconds: %w", err)
	}
	d.Duration = time.Duration(ns)
	return nil
}

func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.String())
}

func Default() Config {
	cwd, _ := os.Getwd()
	return Config{
		Migration: MigrationConfig{
			RootDir:                  cwd,
			KernelRepository:         "https://sirherobrine23.com.br/airoha_en7523/kernel.git",
			KernelRepositoryUpstream: "https://github.com/gregkh/linux.git",
			MainKernel:               "linux",
			BackportKernel:           "linux_backport",
			OpenWrt:                  "openwrt",
			PatcherDir:               "tmp_patcher",
			BranchPrefix:             "airoha_en7523",
			PatcherSource:            0,
		},
		Daemon: DaemonConfig{
			Listen:               "0.0.0.0:2222",
			HostKey:              "/etc/en7523ctl/ssh_host_ed25519_key",
			AuthorizedKeys:       "/etc/en7523ctl/authorized_keys",
			LogDir:               "/var/log/en7523ctl",
			UnifiedGlobalLogFile: "global/serial_global.log",
			RingBytes:            1 << 20,
			ReconnectDelay:       Duration{3 * time.Second},
		},
	}
}

func Load(path string) (Config, error) {
	cfg := Default()
	if path == "" {
		return cfg, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("decode %s: %w", path, err)
	}
	cfg.Normalize()
	return cfg, nil
}

func (c *Config) Normalize() {
	if c.Migration.RootDir == "" {
		c.Migration.RootDir, _ = os.Getwd()
	}
	c.Migration.RootDir = filepath.Clean(c.Migration.RootDir)
	if c.Migration.MainKernel == "" {
		c.Migration.MainKernel = "linux"
	}
	if c.Migration.BackportKernel == "" {
		c.Migration.BackportKernel = "linux_backport"
	}
	if c.Migration.OpenWrt == "" {
		c.Migration.OpenWrt = "openwrt"
	}
	if c.Migration.PatcherDir == "" {
		c.Migration.PatcherDir = "tmp_patcher"
	}
	if c.Migration.BranchPrefix == "" {
		c.Migration.BranchPrefix = "airoha_en7523"
	}
	if c.Daemon.Listen == "" {
		c.Daemon.Listen = "0.0.0.0:2222"
	}
	if c.Daemon.RingBytes <= 0 {
		c.Daemon.RingBytes = 1 << 20
	}
	if c.Daemon.ReconnectDelay.Duration <= 0 {
		c.Daemon.ReconnectDelay.Duration = 3 * time.Second
	}
	if c.Daemon.LogDir == "" {
		c.Daemon.LogDir = "/var/log/en7523ctl"
	}
	if c.Daemon.UnifiedGlobalLogFile == "" {
		c.Daemon.UnifiedGlobalLogFile = "global/serial_global.log"
	}
	if strings.HasPrefix(c.Daemon.AuthorizedKeys, "~") {
		if userDir, err := os.UserHomeDir(); err == nil {
			c.Daemon.AuthorizedKeys = strings.Replace(c.Daemon.AuthorizedKeys, "~", userDir, 1)
		}
	}
	for i := range c.Daemon.Ports {
		p := &c.Daemon.Ports[i]
		if p.Baud == 0 {
			p.Baud = 115200
		}
		if p.DataBits == 0 {
			p.DataBits = 8
		}
		if p.StopBits == 0 {
			p.StopBits = 1
		}
		if p.Parity == "" {
			p.Parity = "none"
		}
		if p.LogFile == "" {
			p.LogFile = "{name}/boots/{yyyy}/{MM}/{dd}/{hh}-{mm}-{ss}_{unix}.log"
		}
		if p.GlobalLogFile == "" {
			p.GlobalLogFile = "{name}/global/serial.log"
		}
		if p.ReadTimeout.Duration <= 0 {
			p.ReadTimeout.Duration = 500 * time.Millisecond
		}
	}
}
