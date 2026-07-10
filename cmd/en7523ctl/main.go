package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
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
	},
	Before: func(ctx context.Context, c *cli.Command) (context.Context, error) {
		configPath := c.String("config")
		cfg, err := config.Load(configPath)
		if err != nil {
			return ctx, err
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
			Action: func(ctx context.Context, c *cli.Command) error {
				mgr, ok := ctx.Value(cmd.Migration).(*migrate.Manager)
				if !ok || mgr == nil {
					return fmt.Errorf("config not loaded")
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
			},
			Action: func(ctx context.Context, c *cli.Command) error {
				cfg, ok := ctx.Value(cmd.ConfigCtx).(config.Config)
				if !ok {
					return fmt.Errorf("config not loaded")
				}
				return serve(ctx, cfg, c.Bool("show-uart-logs"))
			},
		},
		serialCommand(),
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

func serve(ctx context.Context, cfg config.Config, showUartLog bool) error {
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
	return server.Serve(ctx)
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
