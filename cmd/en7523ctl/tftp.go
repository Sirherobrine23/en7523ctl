package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/urfave/cli/v3"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/cmd"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/tftpd"
)

// tftpCommand runs only the TFTP server. Values come from the `tftp` section of
// the configuration file and every one of them can be overridden on the command
// line, which is convenient during a recovery session.
func tftpCommand() *cli.Command {
	return &cli.Command{
		Name:  "tftp",
		Usage: "run the TFTP server that sends and receives device images",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:    "listen",
				Aliases: []string{"l"},
				Usage:   "UDP listen address, for example 0.0.0.0:69",
			},
			&cli.StringFlag{
				Name:    "root",
				Aliases: []string{"r"},
				Usage:   "directory served to clients",
			},
			&cli.StringFlag{
				Name:    "upload-dir",
				Aliases: []string{"u"},
				Usage:   "directory that receives write requests, relative to the root when not absolute",
			},
			&cli.StringSliceFlag{
				Name:  "search-dir",
				Usage: "extra directory to look files up in, may be repeated",
			},
			&cli.BoolFlag{
				Name:  "recursive",
				Usage: "look a requested file up in subdirectories (default)",
			},
			&cli.BoolFlag{
				Name:  "no-recursive",
				Usage: "serve only the exact path sent by the client",
			},
			&cli.IntFlag{
				Name:  "max-depth",
				Usage: "how deep a recursive lookup descends",
			},
			&cli.StringFlag{
				Name:  "engine",
				Usage: "protocol implementation: builtin or pin",
			},
			&cli.BoolFlag{
				Name:  "single-port",
				Usage: "serve every transfer from the listening port (pin engine only)",
			},
			&cli.IntFlag{
				Name:  "anticipate",
				Usage: "packets sent before waiting for an ACK, speeds up slow links (pin engine only)",
			},
			&cli.BoolFlag{
				Name:    "writable",
				Aliases: []string{"w"},
				Usage:   "accept write requests, so a device can upload files",
			},
			&cli.BoolFlag{
				Name:  "read-only",
				Usage: "reject write requests even when the configuration allows them",
			},
			&cli.BoolFlag{
				Name:  "allow-overwrite",
				Usage: "let a write request replace an existing file",
			},
			&cli.BoolFlag{
				Name:  "create-dirs",
				Usage: "create the root and any missing upload directory",
			},
			&cli.IntFlag{
				Name:  "block-size",
				Usage: "largest blksize accepted during option negotiation",
			},
			&cli.DurationFlag{
				Name:  "timeout",
				Usage: "retransmission timeout, for example 2s",
			},
			&cli.IntFlag{
				Name:  "retries",
				Usage: "retransmissions before a transfer is aborted",
			},
			&cli.Int64Flag{
				Name:  "max-file-size",
				Usage: "reject uploads larger than this many bytes, 0 disables the limit",
			},
		},
		Action: func(ctx context.Context, c *cli.Command) error {
			cfg, ok := ctx.Value(cmd.ConfigCtx).(config.Config)
			if !ok {
				return fmt.Errorf("config not loaded")
			}
			tftpCfg := applyTFTPFlags(cfg.TFTP, c)
			server, err := tftpd.New(tftpCfg)
			if err != nil {
				return err
			}
			return server.ListenAndServe(ctx)
		},
	}
}

func applyTFTPFlags(tftpCfg config.TFTPConfig, c *cli.Command) config.TFTPConfig {
	if c.IsSet("listen") {
		tftpCfg.Listen = c.String("listen")
	}
	if c.IsSet("root") {
		tftpCfg.Root = c.String("root")
	}
	if c.IsSet("upload-dir") {
		tftpCfg.UploadDir = c.String("upload-dir")
	}
	if c.IsSet("search-dir") {
		tftpCfg.SearchDirs = append(tftpCfg.SearchDirs, c.StringSlice("search-dir")...)
	}
	if c.IsSet("recursive") {
		recursive := c.Bool("recursive")
		tftpCfg.RecursiveLookup = &recursive
	}
	if c.IsSet("no-recursive") && c.Bool("no-recursive") {
		recursive := false
		tftpCfg.RecursiveLookup = &recursive
	}
	if c.IsSet("max-depth") {
		tftpCfg.MaxLookupDepth = c.Int("max-depth")
	}
	if c.IsSet("engine") {
		tftpCfg.Engine = strings.ToLower(c.String("engine"))
	}
	if c.IsSet("single-port") {
		tftpCfg.SinglePort = c.Bool("single-port")
	}
	if c.IsSet("anticipate") {
		tftpCfg.Anticipate = c.Int("anticipate")
	}
	if c.IsSet("writable") {
		tftpCfg.Writable = c.Bool("writable")
	}
	if c.IsSet("read-only") && c.Bool("read-only") {
		tftpCfg.Writable = false
	}
	if c.IsSet("allow-overwrite") {
		tftpCfg.AllowOverwrite = c.Bool("allow-overwrite")
	}
	if c.IsSet("create-dirs") {
		tftpCfg.CreateDirs = c.Bool("create-dirs")
	}
	if c.IsSet("block-size") {
		tftpCfg.BlockSize = c.Int("block-size")
	}
	if c.IsSet("timeout") {
		tftpCfg.Timeout = config.Duration{Duration: c.Duration("timeout")}
	}
	if c.IsSet("retries") {
		tftpCfg.Retries = c.Int("retries")
	}
	if c.IsSet("max-file-size") {
		tftpCfg.MaxFileSize = c.Int64("max-file-size")
	}
	return tftpCfg
}

// tftpRunsWithDaemon decides whether `serve` also starts the TFTP server. It
// runs by default, `--tftp` forces it on even when the configuration disables
// it, and `--no-tftp` always wins.
func tftpRunsWithDaemon(tftpCfg config.TFTPConfig, force, disable bool) bool {
	if disable {
		return false
	}
	return force || tftpCfg.EnabledOrDefault()
}
