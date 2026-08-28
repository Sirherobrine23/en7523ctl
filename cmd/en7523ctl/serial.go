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
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/progressbar"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/seriald"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/modem/xmodem"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/modem/ymodem"
)

func serialCommand() *cli.Command {
	return &cli.Command{
		Name:  "serial",
		Usage: "run direct serial file transfers",
		Commands: []*cli.Command{
			{
				Name:      "xmodem-send",
				Usage:     "send a file with XMODEM",
				ArgsUsage: "<port> <file>",
				Flags: []cli.Flag{
					&cli.BoolFlag{
						Name:  "1k",
						Usage: "use 1024-byte XMODEM-1K packets",
					},
				},
				Action: func(ctx context.Context, c *cli.Command) error {
					if c.Args().Len() != 2 {
						return errors.New("usage: serial xmodem-send <port> <file>")
					}
					return directXModemSend(ctx, c.Args().Get(0), c.Args().Get(1), c.Bool("1k"))
				},
			},
			{
				Name:      "xmodem-receive",
				Usage:     "receive a file with XMODEM",
				ArgsUsage: "<port> <file>",
				Action: func(ctx context.Context, c *cli.Command) error {
					if c.Args().Len() != 2 {
						return errors.New("usage: serial xmodem-receive <port> <file>")
					}
					return directXModemReceive(ctx, c.Args().Get(0), c.Args().Get(1))
				},
			},
			{
				Name:      "ymodem-send",
				Usage:     "send a file with YMODEM",
				ArgsUsage: "<port> <file> [remote-name]",
				Action: func(ctx context.Context, c *cli.Command) error {
					if c.Args().Len() < 2 || c.Args().Len() > 3 {
						return errors.New("usage: serial ymodem-send <port> <file> [remote-name]")
					}
					name := filepath.Base(c.Args().Get(1))
					if c.Args().Len() == 3 {
						name = c.Args().Get(2)
					}
					return directYModemSend(ctx, c.Args().Get(0), c.Args().Get(1), name)
				},
			},
			{
				Name:      "ymodem-receive",
				Usage:     "receive a file with YMODEM",
				ArgsUsage: "<port> <dir>",
				Action: func(ctx context.Context, c *cli.Command) error {
					if c.Args().Len() != 2 {
						return errors.New("usage: serial ymodem-receive <port> <dir>")
					}
					return directYModemReceive(ctx, c.Args().Get(0), c.Args().Get(1))
				},
			},
		},
	}
}

func directSerialPort(ctx context.Context, name string) (config.SerialPort, error) {
	cfg, ok := ctx.Value(cmd.ConfigCtx).(config.Config)
	if !ok {
		return config.SerialPort{}, errors.New("config not loaded")
	}
	for _, port := range cfg.Daemon.Ports {
		if port.Name == name {
			if port.ReadOnly {
				return config.SerialPort{}, errors.New("serial port is configured read-only")
			}
			return port, nil
		}
	}
	return config.SerialPort{}, fmt.Errorf("unknown serial port %q", name)
}

func directXModemSend(ctx context.Context, portName, path string, oneK bool) error {
	portCfg, err := directSerialPort(ctx, portName)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	port, device, err := seriald.OpenPort(portCfg)
	if err != nil {
		return err
	}
	defer port.Close()

	bar := progressbar.New(os.Stderr, "XMODEM send", int64(len(data)))
	callback := func(state xmodem.Progress) { bar.Update(state.Bytes, state.Total) }
	if oneK {
		err = xmodem.ModemSend1KWithProgress(port, data, callback)
	} else {
		err = xmodem.ModemSendWithProgress(port, data, callback)
	}
	if err != nil {
		bar.Abort("failed")
		return err
	}
	bar.Finish()
	fmt.Fprintf(os.Stderr, "sent %d bytes to %s\n", len(data), device)
	return nil
}

func directXModemReceive(ctx context.Context, portName, path string) error {
	portCfg, err := directSerialPort(ctx, portName)
	if err != nil {
		return err
	}
	port, device, err := seriald.OpenPort(portCfg)
	if err != nil {
		return err
	}
	defer port.Close()

	bar := progressbar.New(os.Stderr, "XMODEM receive", 0)
	data, err := xmodem.ModemReceiveWithProgress(port, func(state xmodem.Progress) {
		bar.Update(state.Bytes, state.Total)
	})
	if err != nil {
		bar.Abort("failed")
		return err
	}
	bar.Finish()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "received %d bytes from %s into %s\n", len(data), device, path)
	return nil
}

func directYModemSend(ctx context.Context, portName, path, name string) error {
	portCfg, err := directSerialPort(ctx, portName)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	port, device, err := seriald.OpenPort(portCfg)
	if err != nil {
		return err
	}
	defer port.Close()

	bar := progressbar.New(os.Stderr, "YMODEM send", int64(len(data)))
	if err := ymodem.ModemSendWithProgress(port, data, name, func(state ymodem.Progress) {
		bar.Update(state.Bytes, state.Total)
	}); err != nil {
		bar.Abort("failed")
		return err
	}
	bar.Finish()
	fmt.Fprintf(os.Stderr, "sent %d bytes to %s as %s\n", len(data), device, name)
	return nil
}

func directYModemReceive(ctx context.Context, portName, dir string) error {
	portCfg, err := directSerialPort(ctx, portName)
	if err != nil {
		return err
	}
	port, device, err := seriald.OpenPort(portCfg)
	if err != nil {
		return err
	}
	defer port.Close()

	bar := progressbar.New(os.Stderr, "YMODEM receive", 0)
	name, data, err := ymodem.ModemReceiveWithProgress(port, func(state ymodem.Progress) {
		bar.Update(state.Bytes, state.Total)
	})
	if err != nil {
		bar.Abort("failed")
		return err
	}
	bar.Finish()
	if name == "" {
		name = "ymodem.bin"
	}
	path := filepath.Join(dir, filepath.Base(name))
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "received %d bytes from %s into %s\n", len(data), device, path)
	return nil
}
