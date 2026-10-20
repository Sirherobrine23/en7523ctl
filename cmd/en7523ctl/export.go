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
	Usage:   "export the backport kernel series to OpenWrt patches",
	Hidden:  true,
	Action: func(ctx context.Context, c *cli.Command) error {
		return fmt.Errorf("use export --new, this command is deprecated")
	},
}

var syncCmd = &cli.Command{
	Name:    "sync-kernels",
	Aliases: []string{"sync_kernels"},
	Usage:   "synchronize airoha_all and its base tag from origin",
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
	Usage: "export a single kernel or U-Boot series to OpenWrt patches",
	Flags: []cli.Flag{
		&cli.StringFlag{Name: "target", Value: "kernel", Usage: "patch target: kernel or u-boot"},
		&cli.StringFlag{Name: "branch", Usage: "U-Boot series branch (u_boot_branch, otherwise current branch)"},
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

		switch c.String("target") {
		case "u-boot", "uboot":
			if c.Bool("new") {
				return fmt.Errorf("--new is only available for the kernel")
			}
			if c.String("branch") != "" {
				mgr.Cfg.UBootBranch = c.String("branch")
			}
			return mgr.ExportUBoot(ctx)
		case "kernel":
			if c.String("branch") != "" {
				return fmt.Errorf("the kernel series branch is airoha_all")
			}
		default:
			return fmt.Errorf("unknown target %q; use kernel or u-boot", c.String("target"))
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
