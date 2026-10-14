package main

import (
	"context"
	"testing"

	"github.com/urfave/cli/v3"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/cmd"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/daemonclient"
)

func TestDaemonClientConfiguration(t *testing.T) {
	cfg := &config.Config{Web: config.WebConfig{
		Listen: "127.0.0.1:8088", Token: "configured-token",
	}}
	for _, tc := range []struct {
		name  string
		ctx   context.Context
		args  []string
		host  string
		token string
	}{
		{name: "default", ctx: context.Background(), host: daemonclient.DefaultHost},
		{name: "loaded pointer", ctx: cmd.SaveContexts(context.Background(), cfg, nil), host: "http://127.0.0.1:8088", token: cfg.Web.Token},
		{name: "legacy value", ctx: context.WithValue(context.Background(), cmd.ConfigCtx, *cfg), host: "http://127.0.0.1:8088", token: cfg.Web.Token},
		{name: "explicit token", ctx: cmd.SaveContexts(context.Background(), cfg, nil), args: []string{"--token", "override"}, host: "http://127.0.0.1:8088", token: "override"},
		{name: "explicit host and token", ctx: cmd.SaveContexts(context.Background(), cfg, nil), args: []string{"--host", "http://remote:9090", "--token", "remote-token"}, host: "http://remote:9090", token: "remote-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command := &cli.Command{
				Name:  "test",
				Flags: []cli.Flag{&cli.StringFlag{Name: "host"}, &cli.StringFlag{Name: "token"}},
				Action: func(ctx context.Context, c *cli.Command) error {
					client, err := daemonClient(ctx, c)
					if err != nil {
						return err
					}
					if client.BaseURL != tc.host || client.Token != tc.token {
						t.Errorf("client host=%q token=%q; want host=%q token=%q", client.BaseURL, client.Token, tc.host, tc.token)
					}
					return nil
				},
			}
			if err := command.Run(tc.ctx, append([]string{"test"}, tc.args...)); err != nil {
				t.Fatal(err)
			}
		})
	}
}
