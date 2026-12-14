package main

import (
	"context"
	"fmt"

	"github.com/urfave/cli/v3"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/cmd"
)

var migrateCmd = &cli.Command{
	Name:    "migrate",
	Aliases: []string{"main"},
	Usage:   "import a single kernel or U-Boot patch series",
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:  "target",
			Value: "kernel",
			Usage: "patch target: kernel or u-boot",
		},
		&cli.StringFlag{
			Name:  "branch",
			Usage: "U-Boot series branch (u_boot_branch, otherwise airoha_all)",
		},
		&cli.StringFlag{
			Name:  "tag",
			Usage: "U-Boot upstream tag (defaults to the OpenWrt package version)",
		},
		&cli.BoolFlag{
			Name:    "from-openwrt",
			Aliases: []string{"openwrt-patches"},
			Usage:   "rebuild airoha_all in main_kernel using OpenWrt project patches",
		},
	},
	Action: func(ctx context.Context, c *cli.Command) error {
		mgr, ok := cmd.MigrateConfig(ctx)
		if !ok || mgr == nil {
			return fmt.Errorf("config not loaded")
		}

		switch c.String("target") {
		case "u-boot", "uboot":
			if c.String("branch") != "" {
				mgr.Cfg.UBootBranch = c.String("branch")
			}
			return mgr.RunUBoot(ctx, c.String("tag"))
		case "kernel":
			if c.String("branch") != "" || c.String("tag") != "" {
				return fmt.Errorf("--branch and --tag are only available for U-Boot")
			}
		default:
			return fmt.Errorf("unknown target %q; use kernel or u-boot", c.String("target"))
		}
		if c.Bool("from-openwrt") {
			mgr.Cfg.PatcherSource = 1
		}
		return mgr.Run(ctx)
	},
}
