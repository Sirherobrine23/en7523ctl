package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/urfave/cli/v3"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/cmd"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/seriald"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/sshserver"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/tftpd"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/webserver"
)

var serverCmd = &cli.Command{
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
		showUartLog, forceTFTP, disableTFTP := c.Bool("show-uart-logs"), c.Bool("tftp"), c.Bool("no-tftp")
		cfg, ok := cmd.ConfigConfig(ctx)
		if !ok {
			return fmt.Errorf("config not loaded")
		}
		if c.Bool("web") {
			cfg.Web.Enabled = true
		}
		if c.Bool("mcp") {
			cfg.Web.MCP.Enabled = true
		}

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

			required := forceTFTP || cfg.TFTP.ExplicitlyEnabled()
			tftpServer, err := tftpd.New(cfg.TFTP)
			if err == nil {
				// The socket is bound before the SSH server starts, so a port that is
				// unavailable is reported now instead of failing silently later.
				err = tftpServer.Listen()
			}
			if err != nil {
				if required {
					return fmt.Errorf("tftp: %w", err)
				}

				hint := ""
				switch {
				case errors.Is(err, os.ErrPermission):
					hint = "; binding a port below 1024 requires CAP_NET_BIND_SERVICE, or use a high port in tftp.listen"
				case errors.Is(err, os.ErrNotExist):
					hint = "; point tftp.root at an existing directory or set tftp.create_dirs"
				}
				log.Printf("tftp server not started: %v%s", err, hint)
				goto endtftp
			}

			server.AttachTFTP(tftpServer)
			go func() {
				if err := tftpServer.Serve(ctx); err != nil && ctx.Err() == nil {
					log.Printf("tftp server stopped: %v", err)
				}
			}()

			if err != nil {
				return err
			}
		endtftp:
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
	},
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
