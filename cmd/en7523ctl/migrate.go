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
	Usage:   "migrate kernel/OpenWrt patch branches",
	Flags: []cli.Flag{
		&cli.BoolFlag{
			Name:    "from-openwrt",
			Aliases: []string{"openwrt-patches"},
			Usage:   "import EN7523 topic branches from OpenWrt patches instead of main Linux kernel branches",
		},
	},
	Action: func(ctx context.Context, c *cli.Command) error {
		mgr, ok := cmd.MigrateConfig(ctx)
		if !ok || mgr == nil {
			return fmt.Errorf("config not loaded")
		}
		if c.Bool("from-openwrt") {
			mgr.Cfg.PatcherSource = 1
		}
		return mgr.Run(ctx)
	},
}
