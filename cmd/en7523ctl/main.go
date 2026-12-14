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
)

var app = &cli.Command{
	Name:        "air75ctl",
	Description: "tools to manager UART logs and patcher migrations",
	Usage:       "run ssh with serve or migrate patcher with migrate commands",

	EnableShellCompletion:           true,
	ShellComplete:                   cli.DefaultRootCommandComplete,
	ConfigureShellCompletionCommand: configureShellCompletionCommand,

	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:    "config",
			Usage:   "Configuration file",
			Aliases: []string{"c"},
			Value:   "./config.json",
			Sources: cli.EnvVars("AIR75CTL_CONFIG", "EN7523CTL_CONFIG"),
		},
		&cli.StringFlag{
			Name:    "host",
			Usage:   "air75ctl daemon HTTP address for client commands",
			Aliases: []string{"H"},
			Sources: cli.EnvVars("AIR75CTL_HOST", "EN7523CTL_HOST"),
		},
		&cli.StringFlag{
			Name:    "token",
			Usage:   "Bearer token for the en7523ctl daemon API",
			Sources: cli.EnvVars("AIR75CTL_TOKEN", "EN7523CTL_TOKEN"),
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
		ctx = cmd.SaveContexts(ctx, cfg, mgr)
		return ctx, err
	},
	Commands: []*cli.Command{
		migrateCmd,
		exportCmd,
		exportDecCmd,
		syncCmd,
		serverCmd,
		serialCmd,
		tftpCmd,
		netbootCmd,
		mcpCmd,
		portsCmd,
		consoleCmd,
		xmodemSendCmd,
		ymodemSendCmd,
		xmodemRecCmd,
		ymodemRecCmd,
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
				cfg, ok := cmd.ConfigConfig(ctx)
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
