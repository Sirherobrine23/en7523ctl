package main

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/urfave/cli/v3"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/cmd"
)

var exportDecCmd = &cli.Command{
	Name:    "export-new",
	Aliases: []string{"export_new"},
	Usage:   "export backport kernel branches to OpenWrt patches",
	Hidden:  true,
	Action: func(ctx context.Context, c *cli.Command) error {
		return fmt.Errorf("use export --new, this command is deprecated")
	},
}

var syncCmd = &cli.Command{
	Name:    "sync-kernels",
	Aliases: []string{"sync_kernels"},
	Usage:   "synchronize local EN7523 branches from origin",
	Action: func(ctx context.Context, c *cli.Command) error {
		mgr, ok := cmd.MigrateConfig(ctx)
		if !ok || mgr == nil {
			return fmt.Errorf("config not loaded")
		}
		return mgr.SyncKernels(ctx)
	},
}

var exportCmd = &cli.Command{
	Name:  "export",
	Usage: "export main kernel branches to OpenWrt patches",
	Flags: []cli.Flag{
		&cli.BoolFlag{
			Name:    "new",
			Aliases: []string{"N"},
		},
	},
	Action: func(ctx context.Context, c *cli.Command) error {
		mgr, ok := cmd.MigrateConfig(ctx)
		if !ok || mgr == nil {
			return fmt.Errorf("config not loaded")
		}
		v, err := mgr.DetectKernelVersion()
		if err != nil {
			return err
		}
		out := filepath.Join(mgr.OpenWrtPath(), "target/linux/airoha", "patches-"+v.PatchVersion)

		if c.Bool("new") {
			return mgr.Export(ctx, mgr.BackportKernelPath(), out)
		}
		return mgr.Export(ctx, mgr.MainKernelPath(), out)
	},
}
