package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/urfave/cli/v3"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/cmd"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/daemonclient"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/modemcmd"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/progressbar"
)

func init() {
	app.Commands = append(app.Commands, clientCommands()...)
	app.ConfigureShellCompletionCommand = configureShellCompletionCommand
}

func daemonClient(ctx context.Context, c *cli.Command) (*daemonclient.Client, error) {
	host := c.String("host")
	token := c.String("token")
	if host == "" {
		if cfg, ok := ctx.Value(cmd.ConfigCtx).(config.Config); ok {
			host = cfg.Web.Listen
			if token == "" {
				token = cfg.Web.Token
			}
		}
	}
	return daemonclient.New(host, token)
}

func clientCommands() []*cli.Command {
	return []*cli.Command{
		{
			Name:    "ports",
			Aliases: []string{"ps"},
			Usage:   "list serial ports from the running en7523ctl daemon",
			Action: func(ctx context.Context, c *cli.Command) error {
				client, err := daemonClient(ctx, c)
				if err != nil {
					return err
				}
				ports, err := client.Ports(ctx)
				if err != nil {
					return err
				}
				for _, st := range ports {
					fmt.Fprintln(os.Stdout, daemonclient.ParsePortStatus(st))
				}
				return nil
			},
		},
		{
			Name:      "console",
			Aliases:   []string{"attach"},
			Usage:     "attach the local terminal to a daemon-managed UART",
			ArgsUsage: "<port>",
			Action: func(ctx context.Context, c *cli.Command) error {
				if c.Args().Len() != 1 {
					return errors.New("usage: en7523ctl console <port>")
				}
				client, err := daemonClient(ctx, c)
				if err != nil {
					return err
				}
				return client.Console(ctx, c.Args().Get(0), os.Stdin, os.Stdout, os.Stderr)
			},
		},
		{
			Name:          "xmodem-send",
			Aliases:       []string{"xsend"},
			Usage:         "send a local file through a daemon-managed UART using XMODEM",
			ArgsUsage:     "<port> <file>",
			ShellComplete: completeModemCommand,
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "pre-send", Usage: "UART command before sending; supports {fileSize}, {fileSizeHex}, {fileName}, {remoteName}; appends Enter"},
				&cli.StringFlag{Name: "post-send", Usage: "UART command after successful sending; supports the same placeholders as --pre-send; appends Enter"},
				&cli.BoolFlag{Name: "1k", Usage: "use 1024-byte XMODEM-1K packets"},
			},
			Action: func(ctx context.Context, c *cli.Command) error {
				if c.Args().Len() != 2 {
					return errors.New("usage: en7523ctl xmodem-send <port> <file> [--1k] [--pre-send command] [--post-send command]")
				}
				client, err := daemonClient(ctx, c)
				if err != nil {
					return err
				}
				path := c.Args().Get(1)
				st, err := os.Stat(path)
				if err != nil {
					return err
				}
				bar := progressbar.New(os.Stderr, "XMODEM send", st.Size())
				err = client.SendFileWithCommands(ctx, c.Args().Get(0), path, "xmodem", filepath.Base(path), c.Bool("1k"), modemSendCommands(c), bar.Update)
				if err != nil {
					bar.Abort("failed")
					return err
				}
				bar.Finish()
				fmt.Fprintf(os.Stderr, "sent %d bytes from %s\n", st.Size(), path)
				return nil
			},
		},
		{
			Name:          "ymodem-send",
			Aliases:       []string{"ysend"},
			Usage:         "send a local file through a daemon-managed UART using YMODEM",
			ArgsUsage:     "<port> <file> [remote-name]",
			ShellComplete: completeModemCommand,
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "pre-send", Usage: "UART command before sending; supports {fileSize}, {fileSizeHex}, {fileName}, {remoteName}; appends Enter"},
				&cli.StringFlag{Name: "post-send", Usage: "UART command after successful sending; supports the same placeholders as --pre-send; appends Enter"},
			},
			Action: func(ctx context.Context, c *cli.Command) error {
				if c.Args().Len() < 2 || c.Args().Len() > 3 {
					return errors.New("usage: en7523ctl ymodem-send <port> <file> [remote-name] [--pre-send command] [--post-send command]")
				}
				client, err := daemonClient(ctx, c)
				if err != nil {
					return err
				}
				path := c.Args().Get(1)
				st, err := os.Stat(path)
				if err != nil {
					return err
				}
				remoteName := filepath.Base(path)
				if c.Args().Len() == 3 {
					remoteName = c.Args().Get(2)
				}
				bar := progressbar.New(os.Stderr, "YMODEM send", st.Size())
				err = client.SendFileWithCommands(ctx, c.Args().Get(0), path, "ymodem", remoteName, false, modemSendCommands(c), bar.Update)
				if err != nil {
					bar.Abort("failed")
					return err
				}
				bar.Finish()
				fmt.Fprintf(os.Stderr, "sent %d bytes from %s as %s\n", st.Size(), path, remoteName)
				return nil
			},
		},
		{
			Name:          "xmodem-receive",
			Aliases:       []string{"xrecv"},
			Usage:         "receive XMODEM from a daemon-managed UART into the local PWD",
			ArgsUsage:     "<port> [file]",
			ShellComplete: completeModemCommand,
			Action: func(ctx context.Context, c *cli.Command) error {
				if c.Args().Len() < 1 || c.Args().Len() > 2 {
					return errors.New("usage: en7523ctl xmodem-receive <port> [file]")
				}
				client, err := daemonClient(ctx, c)
				if err != nil {
					return err
				}
				destination := "xmodem-receive.bin"
				if c.Args().Len() == 2 {
					destination = c.Args().Get(1)
				}
				path, n, err := client.ReceiveFile(ctx, c.Args().Get(0), "xmodem", destination)
				if err != nil {
					return err
				}
				fmt.Fprintf(os.Stderr, "received %d bytes into %s\n", n, path)
				return nil
			},
		},
		{
			Name:          "ymodem-receive",
			Aliases:       []string{"yrecv"},
			Usage:         "receive YMODEM from a daemon-managed UART into the local PWD",
			ArgsUsage:     "<port> [dir]",
			ShellComplete: completeModemCommand,
			Action: func(ctx context.Context, c *cli.Command) error {
				if c.Args().Len() < 1 || c.Args().Len() > 2 {
					return errors.New("usage: en7523ctl ymodem-receive <port> [dir]")
				}
				client, err := daemonClient(ctx, c)
				if err != nil {
					return err
				}
				dir := "."
				if c.Args().Len() == 2 {
					dir = c.Args().Get(1)
				}
				path, n, err := client.ReceiveFile(ctx, c.Args().Get(0), "ymodem", dir)
				if err != nil {
					return err
				}
				fmt.Fprintf(os.Stderr, "received %d bytes into %s\n", n, path)
				return nil
			},
		},
	}
}

func modemSendCommands(c *cli.Command) modemcmd.Commands {
	return modemcmd.Commands{PreSend: c.String("pre-send"), PostSend: c.String("post-send")}
}
