package main

import (
	"context"
	"errors"
	"os"

	"github.com/urfave/cli/v3"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/cmd"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/mcpstdio"
)

func init() {
	app.Commands = append(app.Commands, mcpCommand())
}

func mcpCommand() *cli.Command {
	return &cli.Command{
		Name:  "mcp",
		Usage: "run an MCP client transport for a running en7523ctl daemon",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "local",
				Usage: "serve MCP over local stdio and proxy requests to the en7523ctl daemon",
			},
			&cli.StringFlag{
				Name:    "path",
				Usage:   "daemon MCP HTTP path (defaults to web.mcp.path or /mcp)",
				Sources: cli.EnvVars("EN7523CTL_MCP_PATH"),
			},
			&cli.IntFlag{
				Name:  "max-message-bytes",
				Usage: "maximum MCP stdio request/response size",
				Value: mcpstdio.DefaultMaxMessage,
			},
		},
		Action: func(ctx context.Context, c *cli.Command) error {
			if !c.Bool("local") {
				return errors.New("select a transport: use 'en7523ctl mcp --local' for local stdio; use 'en7523ctl serve --mcp' to expose the daemon HTTP MCP endpoint")
			}

			client, err := daemonClient(ctx, c)
			if err != nil {
				return err
			}
			path := c.String("path")
			if path == "" {
				if cfg, ok := ctx.Value(cmd.ConfigCtx).(config.Config); ok {
					path = cfg.Web.MCP.Path
				}
			}
			if path == "" {
				path = mcpstdio.DefaultPath
			}

			bridge := &mcpstdio.Bridge{
				Client:          client,
				Path:            path,
				Stdin:           os.Stdin,
				Stdout:          os.Stdout,
				Stderr:          os.Stderr,
				MaxMessageBytes: c.Int("max-message-bytes"),
			}
			return bridge.Serve(ctx)
		},
	}
}
