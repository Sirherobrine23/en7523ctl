package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"golang.org/x/crypto/ssh"

	"github.com/urfave/cli/v3"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/cmd"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/migrate"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/seriald"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/sshserver"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/tftpd"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/webserver"
)

var app = &cli.Command{
	Name:           "en7523ctl",
	DefaultCommand: "migrate",
	Description:    "tools to manager UART logs and patcher migrations",
	Usage:          "run ssh with serve or migrate patcher with main/migrate",

	EnableShellCompletion: true,
	ShellComplete:         cli.DefaultRootCommandComplete,

	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:    "config",
			Usage:   "Configuration file",
			Aliases: []string{"c"},
			Value:   "./config.json",
			Sources: cli.EnvVars("EN7523CTL_CONFIG"),
		},
		&cli.StringFlag{
			Name:    "host",
			Usage:   "en7523ctl daemon HTTP address for client commands",
			Aliases: []string{"H"},
			Sources: cli.EnvVars("EN7523CTL_HOST"),
		},
		&cli.StringFlag{
			Name:    "token",
			Usage:   "Bearer token for the en7523ctl daemon API",
			Sources: cli.EnvVars("EN7523CTL_TOKEN"),
		},
	},
	Before: func(ctx context.Context, c *cli.Command) (context.Context, error) {
		configPath := c.String("config")
		cfg, err := config.Load(configPath)
		if err != nil {
			// Commands such as `tftp` are useful during a recovery session
			// without any configuration file. An explicitly requested file is
			// still required to exist.
			if !errors.Is(err, os.ErrNotExist) || configPath != "./config.json" {
				return ctx, err
			}
			cfg = config.Default()
			err = nil
		}
		cfg.Normalize()

		mgr := migrate.New(cfg.Migration)
		ctx = context.WithValue(ctx, cmd.ConfigCtx, cfg)
		ctx = context.WithValue(ctx, cmd.Migration, mgr)

		return ctx, err
	},
	Commands: []*cli.Command{
		{
			Name:    "migrate",
			Aliases: []string{"main"},
			Usage:   "migrate kernel/OpenWrt patch branches",
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:    "from-openwrt",
					Aliases: []string{"openwrt-patches"},
					Usage:   "import EN7523 topic branches from OpenWrt patches instead of main Linux kernel branches",
				},
			},
			Action: func(ctx context.Context, c *cli.Command) error {
				mgr, ok := ctx.Value(cmd.Migration).(*migrate.Manager)
				if !ok || mgr == nil {
					return fmt.Errorf("config not loaded")
				}
				if c.Bool("from-openwrt") {
					mgr.Cfg.PatcherSource = 1
				}
				return mgr.Run(ctx)
			},
		},
		{
			Name:  "export",
			Usage: "export main kernel branches to OpenWrt patches",
			Action: func(ctx context.Context, c *cli.Command) error {
				mgr, ok := ctx.Value(cmd.Migration).(*migrate.Manager)
				if !ok || mgr == nil {
					return fmt.Errorf("config not loaded")
				}
				v, err := mgr.DetectKernelVersion()
				if err != nil {
					return err
				}
				out := filepath.Join(mgr.OpenWrtPath(), "target/linux/airoha", "patches-"+v.PatchVersion)
				return mgr.Export(ctx, mgr.MainKernelPath(), out)
			},
		},
		{
			Name:    "export-new",
			Aliases: []string{"export_new"},
			Usage:   "export backport kernel branches to OpenWrt patches",
			Action: func(ctx context.Context, c *cli.Command) error {
				mgr, ok := ctx.Value(cmd.Migration).(*migrate.Manager)
				if !ok || mgr == nil {
					return fmt.Errorf("config not loaded")
				}
				v, err := mgr.DetectKernelVersion()
				if err != nil {
					return err
				}
				out := filepath.Join(mgr.OpenWrtPath(), "target/linux/airoha", "patches-"+v.PatchVersion)
				return mgr.Export(ctx, mgr.BackportKernelPath(), out)
			},
		},
		{
			Name:    "sync-kernels",
			Aliases: []string{"sync_kernels"},
			Usage:   "synchronize local EN7523 branches from origin",
			Action: func(ctx context.Context, c *cli.Command) error {
				mgr, ok := ctx.Value(cmd.Migration).(*migrate.Manager)
				if !ok || mgr == nil {
					return fmt.Errorf("config not loaded")
				}
				return mgr.SyncKernels(ctx)
			},
		},
		{
			Name:    "server",
			Aliases: []string{"serve", "daemon"},
			Usage:   "run serial collector and SSH server",
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:  "show-uart-logs",
					Usage: "Show uart log with daemon log",
				},
				&cli.BoolFlag{
					Name:  "tftp",
					Usage: "start the TFTP server even when tftp.enabled is false, and fail when it cannot start",
				},
				&cli.BoolFlag{
					Name:  "no-tftp",
					Usage: "run only the serial collector and SSH server",
				},
				&cli.BoolFlag{
					Name:  "web",
					Usage: "enable the web serial terminal for this run",
				},
				&cli.BoolFlag{
					Name:  "mcp",
					Usage: "enable the MCP HTTP endpoint for this run",
				},
			},
			Action: func(ctx context.Context, c *cli.Command) error {
				cfg, ok := ctx.Value(cmd.ConfigCtx).(config.Config)
				if !ok {
					return fmt.Errorf("config not loaded")
				}
				if c.Bool("web") {
					cfg.Web.Enabled = true
				}
				if c.Bool("mcp") {
					cfg.Web.MCP.Enabled = true
				}
				return serve(ctx, cfg, c.Bool("show-uart-logs"), c.Bool("tftp"), c.Bool("no-tftp"))
			},
		},
		serialCommand(),
		tftpCommand(),
		{
			Name:  "keygen",
			Usage: "generate an Ed25519 SSH host key",
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:    "host-key",
					Aliases: []string{"k"},
				},
			},
			Action: func(ctx context.Context, c *cli.Command) error {
				cfg, ok := ctx.Value(cmd.ConfigCtx).(config.Config)
				if !ok {
					return fmt.Errorf("config not loaded")
				}

				path := cfg.Daemon.HostKey
				if spath := c.String("host-key"); spath != "" {
					path = spath
				}
				return keygen(path)
			},
		},
	},
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := app.Run(ctx, os.Args); err != nil {
		var exitErr cli.ExitCoder

		fmt.Fprintf(os.Stderr, "error: %s\n", err)
		if errors.As(err, &exitErr) {
			os.Exit(exitErr.ExitCode())
		}
		os.Exit(1)
	}
}

func serve(ctx context.Context, cfg config.Config, showUartLog, forceTFTP, disableTFTP bool) error {
	if len(cfg.Daemon.Ports) == 0 {
		return errors.New("daemon.ports is empty")
	}
	hub, err := seriald.NewHub(cfg.Daemon, showUartLog)
	if err != nil {
		return err
	}
	hub.Run(ctx)
	server, err := sshserver.New(cfg.Daemon, hub)
	if err != nil {
		return err
	}

	// The TFTP server runs alongside the serial daemon by default. It is only
	// skipped when the configuration or the command line asks for it.
	var tftpServer *tftpd.Server
	if tftpRunsWithDaemon(cfg.TFTP, forceTFTP, disableTFTP) {
		tftpServer, err = startTFTP(ctx, cfg.TFTP, server, forceTFTP)
		if err != nil {
			return err
		}
	}

	if !cfg.Web.Enabled && !cfg.Web.MCP.Enabled {
		return server.Serve(ctx)
	}

	httpServer, err := webserver.New(cfg.Web, hub)
	if err != nil {
		return err
	}
	httpServer.AttachTFTP(tftpServer)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errCh := make(chan error, 2)
	go func() { errCh <- server.Serve(runCtx) }()
	go func() { errCh <- httpServer.Serve(runCtx) }()
	err = <-errCh
	cancel()
	return err
}

// startTFTP binds and runs the TFTP server. When the configuration or the
// --tftp flag asks for it explicitly, a failure stops the daemon; otherwise the
// serial daemon keeps running and the reason is logged, so a host without the
// privileges for UDP/69 or without the served directory still collects UART
// logs.
func startTFTP(ctx context.Context, cfg config.TFTPConfig, server *sshserver.Server, forced bool) (*tftpd.Server, error) {
	required := forced || cfg.ExplicitlyEnabled()

	tftpServer, err := tftpd.New(cfg)
	if err == nil {
		// The socket is bound before the SSH server starts, so a port that is
		// unavailable is reported now instead of failing silently later.
		err = tftpServer.Listen()
	}
	if err != nil {
		if required {
			return nil, fmt.Errorf("tftp: %w", err)
		}
		hint := ""
		switch {
		case errors.Is(err, os.ErrPermission):
			hint = "; binding a port below 1024 requires CAP_NET_BIND_SERVICE, or use a high port in tftp.listen"
		case errors.Is(err, os.ErrNotExist):
			hint = "; point tftp.root at an existing directory or set tftp.create_dirs"
		}
		log.Printf("tftp server not started: %v%s", err, hint)
		return nil, nil
	}

	server.AttachTFTP(tftpServer)
	go func() {
		if err := tftpServer.Serve(ctx); err != nil && ctx.Err() == nil {
			log.Printf("tftp server stopped: %v", err)
		}
	}()
	return tftpServer, nil
}

func keygen(path string) error {
	if path == "" {
		return errors.New("host key path is empty")
	}
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s already exists", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	block := &pem.Block{Type: "PRIVATE KEY", Bytes: der}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		return err
	}
	pub, err := ssh.NewPublicKey(private.Public())
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".pub", ssh.MarshalAuthorizedKey(pub), 0o644); err != nil {
		return err
	}
	fmt.Printf("created %s and %s.pub\n", path, path)
	return nil
}
