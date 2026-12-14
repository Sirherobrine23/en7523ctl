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
	TFTP      TFTPConfig      `json:"tftp"`
	Netboot   NetbootConfig   `json:"netboot"`
	Web       WebConfig       `json:"web"`
}

type MigrationConfig struct {
	RootDir                  string `json:"root_dir"`
	KernelRepository         string `json:"kernel_repository"`
	KernelRepositoryUpstream string `json:"kernel_repository_upstream"`
	MainKernel               string `json:"main_kernel"`
	OpenWrt                  string `json:"openwrt"`
	UBoot                    string `json:"u_boot"`
	UBootRepositoryUpstream  string `json:"u_boot_repository_upstream"`
	UBootBranch              string `json:"u_boot_branch"`
	PatcherSource            int    `json:"patcher_source"`
	IgnoreGeneric            bool   `json:"ignore_generic"`
	Push                     bool   `json:"push"`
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

// WebConfig exposes the serial hub through a browser UI and, optionally, an
// MCP Streamable HTTP endpoint. Both share the same listener and bearer token.
type WebConfig struct {
	Enabled        bool   `json:"enabled"`
	Listen         string `json:"listen"`
	Token          string `json:"token"`
	MaxUploadBytes int64  `json:"max_upload_bytes"`
	// SessionTimeout is retained for configuration compatibility. Shared WebSocket
	// consoles do not hold an idle writable lease, so it currently has no effect.
	SessionTimeout Duration  `json:"session_timeout"`
	MCP            MCPConfig `json:"mcp"`
}

type MCPConfig struct {
	Enabled      bool     `json:"enabled"`
	Path         string   `json:"path"`
	MaxReadBytes int      `json:"max_read_bytes"`
	MaxWait      Duration `json:"max_wait"`
}

// TFTPConfig describes the built-in TFTP server used to send images to a
// bootloader and to receive dumps written back by the device.
type TFTPConfig struct {
	Enabled         *bool    `json:"enabled"`
	Engine          string   `json:"engine"`
	Listen          string   `json:"listen"`
	Root            string   `json:"root"`
	UploadDir       string   `json:"upload_dir"`
	SearchDirs      []string `json:"search_dirs"`
	RecursiveLookup *bool    `json:"recursive_lookup"`
	MaxLookupDepth  int      `json:"max_lookup_depth"`
	Writable        bool     `json:"writable"`
	AllowOverwrite  bool     `json:"allow_overwrite"`
	CreateDirs      bool     `json:"create_dirs"`
	MaxFileSize     int64    `json:"max_file_size"`
	BlockSize       int      `json:"block_size"`
	Timeout         Duration `json:"timeout"`
	Retries         int      `json:"retries"`
	SinglePort      bool     `json:"single_port"`
	Anticipate      int      `json:"anticipate"`
}

// NetbootConfig describes the built-in BOOTP/DHCP server used to hand out an
// IP address and boot filename (e.g. initramfs image) to devices such as
// MikroTik RouterBOOT or U-Boot clients.
type NetbootConfig struct {
	Enabled    bool     `json:"enabled"`
	Listen     string   `json:"listen"`
	Interface  string   `json:"interface"`
	ServerIP   string   `json:"server_ip"`
	Netmask    string   `json:"netmask"`
	RangeStart string   `json:"range_start"`
	RangeEnd   string   `json:"range_end"`
	LeaseTime  Duration `json:"lease_time"`
	BootFile   string   `json:"boot_file"`
	LogPackets bool     `json:"log_packets"`
}

// Engine names accepted by tftp.engine.
const (
	TFTPEngineBuiltin = "builtin"
	TFTPEnginePin     = "pin"
)

// EnabledOrDefault reports whether `serve` starts the TFTP server. It runs
// together with the serial daemon unless the configuration turns it off with
// "enabled": false.
func (t TFTPConfig) EnabledOrDefault() bool {
	return t.Enabled == nil || *t.Enabled
}

// ExplicitlyEnabled reports whether the configuration asks for the TFTP server
// on purpose. A failure to start is fatal in that case, while an implicit
// start only logs a warning and lets the serial daemon run.
func (t TFTPConfig) ExplicitlyEnabled() bool {
	return t.Enabled != nil && *t.Enabled
}

// RecursiveEnabled reports whether a requested file may be searched in
// subdirectories. Lookup is recursive unless the configuration disables it
// explicitly with "recursive_lookup": false.
func (t TFTPConfig) RecursiveEnabled() bool {
	return t.RecursiveLookup == nil || *t.RecursiveLookup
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

func Default() *Config {
	cwd, _ := os.Getwd()
	return &Config{
		Migration: MigrationConfig{
			RootDir:                  cwd,
			KernelRepository:         "https://sirherobrine23.com.br/airoha_en7523/kernel.git",
			KernelRepositoryUpstream: "https://github.com/gregkh/linux.git",
			MainKernel:               "linux",
			OpenWrt:                  "openwrt",
			UBoot:                    "u-boot",
			UBootRepositoryUpstream:  "https://github.com/u-boot/u-boot.git",
			UBootBranch:              "",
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
		Web: WebConfig{
			Listen:         "127.0.0.1:8080",
			MaxUploadBytes: 256 << 20,
			SessionTimeout: Duration{30 * time.Minute},
			MCP: MCPConfig{
				Path:         "/mcp",
				MaxReadBytes: 64 << 10,
				MaxWait:      Duration{30 * time.Second},
			},
		},
		TFTP: TFTPConfig{
			Engine:         TFTPEngineBuiltin,
			Listen:         "0.0.0.0:69",
			Root:           "/srv/tftp",
			UploadDir:      "uploads",
			MaxLookupDepth: 8,
			Writable:       false,
			AllowOverwrite: false,
			CreateDirs:     false,
			BlockSize:      1428,
			Timeout:        Duration{2 * time.Second},
			Retries:        5,
		},
		Netboot: NetbootConfig{
			Enabled:    false,
			Listen:     "0.0.0.0:67",
			ServerIP:   "192.168.1.10",
			Netmask:    "255.255.255.0",
			RangeStart: "192.168.1.100",
			RangeEnd:   "192.168.1.200",
			LeaseTime:  Duration{10 * time.Minute},
		},
	}
}

func Load(path string) (*Config, error) {
	cfg := Default()
	if path == "" {
		return cfg, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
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
	if c.Migration.OpenWrt == "" {
		c.Migration.OpenWrt = "openwrt"
	}
	if c.Migration.UBoot == "" {
		c.Migration.UBoot = "u-boot"
	}
	if c.Migration.UBootRepositoryUpstream == "" {
		c.Migration.UBootRepositoryUpstream = "https://github.com/u-boot/u-boot.git"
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
	if c.Web.Listen == "" {
		c.Web.Listen = "127.0.0.1:8080"
	}
	if c.Web.MaxUploadBytes <= 0 {
		c.Web.MaxUploadBytes = 256 << 20
	}
	if c.Web.SessionTimeout.Duration <= 0 {
		c.Web.SessionTimeout.Duration = 30 * time.Minute
	}
	if c.Web.MCP.Path == "" {
		c.Web.MCP.Path = "/mcp"
	}
	if !strings.HasPrefix(c.Web.MCP.Path, "/") {
		c.Web.MCP.Path = "/" + c.Web.MCP.Path
	}
	if c.Web.MCP.MaxReadBytes <= 0 {
		c.Web.MCP.MaxReadBytes = 64 << 10
	}
	if c.Web.MCP.MaxWait.Duration <= 0 {
		c.Web.MCP.MaxWait.Duration = 30 * time.Second
	}
	if c.TFTP.Listen == "" {
		c.TFTP.Listen = "0.0.0.0:69"
	}
	if c.TFTP.Root == "" {
		c.TFTP.Root = "/srv/tftp"
	}
	if strings.HasPrefix(c.TFTP.Root, "~") {
		if userDir, err := os.UserHomeDir(); err == nil {
			c.TFTP.Root = strings.Replace(c.TFTP.Root, "~", userDir, 1)
		}
	}
	if c.TFTP.Engine == "" {
		c.TFTP.Engine = TFTPEngineBuiltin
	}
	c.TFTP.Engine = strings.ToLower(c.TFTP.Engine)
	if strings.HasPrefix(c.TFTP.UploadDir, "~") {
		if userDir, err := os.UserHomeDir(); err == nil {
			c.TFTP.UploadDir = strings.Replace(c.TFTP.UploadDir, "~", userDir, 1)
		}
	}
	for i, dir := range c.TFTP.SearchDirs {
		if strings.HasPrefix(dir, "~") {
			if userDir, err := os.UserHomeDir(); err == nil {
				c.TFTP.SearchDirs[i] = strings.Replace(dir, "~", userDir, 1)
			}
		}
	}
	if c.TFTP.MaxLookupDepth <= 0 {
		c.TFTP.MaxLookupDepth = 8
	}
	if c.TFTP.Anticipate < 0 {
		c.TFTP.Anticipate = 0
	}
	if c.TFTP.BlockSize <= 0 {
		c.TFTP.BlockSize = 1428
	}
	if c.TFTP.BlockSize < 8 {
		c.TFTP.BlockSize = 8
	}
	if c.TFTP.BlockSize > 65464 {
		c.TFTP.BlockSize = 65464
	}
	if c.TFTP.Timeout.Duration <= 0 {
		c.TFTP.Timeout.Duration = 2 * time.Second
	}
	if c.TFTP.Retries <= 0 {
		c.TFTP.Retries = 5
	}
	if c.TFTP.MaxFileSize < 0 {
		c.TFTP.MaxFileSize = 0
	}
	if c.Netboot.Listen == "" {
		c.Netboot.Listen = "0.0.0.0:67"
	}
	if c.Netboot.Netmask == "" {
		c.Netboot.Netmask = "255.255.255.0"
	}
	if c.Netboot.RangeStart == "" {
		c.Netboot.RangeStart = "192.168.1.100"
	}
	if c.Netboot.RangeEnd == "" {
		c.Netboot.RangeEnd = "192.168.1.200"
	}
	if c.Netboot.LeaseTime.Duration <= 0 {
		c.Netboot.LeaseTime.Duration = 10 * time.Minute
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
