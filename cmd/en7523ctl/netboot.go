package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/urfave/cli/v3"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/bootpd"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/cmd"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
)

var netbootCmd = &cli.Command{
	Name:    "netboot",
	Aliases: []string{"bootp", "dhcp"},
	Usage:   "manage or run the BOOTP/DHCP netboot server (e.g. MikroTik initramfs)",
	Commands: []*cli.Command{
		{
			Name:  "status",
			Usage: "show BOOTP/DHCP netboot status from the running daemon",
			Action: func(ctx context.Context, c *cli.Command) error {
				client, err := daemonClient(ctx, c)
				if err != nil {
					return err
				}
				st, err := client.NetbootStatus(ctx)
				if err != nil {
					return err
				}
				printNetbootStatus(st)
				return nil
			},
		},
		{
			Name:      "set",
			Usage:     "override the daemon's BOOTP/DHCP boot file (uploads local files to a temporary file without touching config.json)",
			ArgsUsage: "<file-or-tftp-name>",
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:  "as",
					Usage: "boot filename advertised over BOOTP/DHCP when uploading a local file (defaults to basename)",
				},
				&cli.BoolFlag{
					Name:  "upload",
					Usage: "force uploading a local file to a temporary file on the daemon",
				},
				&cli.BoolFlag{
					Name:    "remote",
					Aliases: []string{"name-only"},
					Usage:   "treat the argument as a filename already present in the daemon's TFTP root/search_dirs",
				},
			},
			Action: func(ctx context.Context, c *cli.Command) error {
				if c.Args().Len() != 1 {
					return errors.New("usage: en7523ctl netboot set <file-or-tftp-name> [--as name] [--upload | --remote]")
				}
				forceUpload := c.Bool("upload")
				forceRemote := c.Bool("remote")
				if forceUpload && forceRemote {
					return errors.New("--upload and --remote cannot be used together")
				}

				arg := c.Args().Get(0)
				client, err := daemonClient(ctx, c)
				if err != nil {
					return err
				}

				useUpload := forceUpload
				if !forceUpload && !forceRemote {
					if info, statErr := os.Stat(arg); statErr == nil && info.Mode().IsRegular() {
						useUpload = true
					}
				}

				var st bootpd.Status
				if useUpload {
					remoteName := c.String("as")
					if remoteName == "" {
						remoteName = filepath.Base(arg)
					}
					st, err = client.UploadNetbootFile(ctx, arg, remoteName)
					if err != nil {
						return err
					}
					fmt.Fprintf(os.Stderr, "uploaded %s to daemon temporary file as %q\n", arg, st.ActiveBootFile)
				} else {
					st, err = client.SetNetbootFile(ctx, arg)
					if err != nil {
						return err
					}
					fmt.Fprintf(os.Stderr, "set daemon netboot file to %q\n", st.ActiveBootFile)
				}
				printNetbootStatus(st)
				return nil
			},
		},
		{
			Name:  "reset",
			Usage: "clear the runtime boot file override (removing any temporary file) and revert to config.json",
			Action: func(ctx context.Context, c *cli.Command) error {
				client, err := daemonClient(ctx, c)
				if err != nil {
					return err
				}
				st, err := client.ResetNetbootFile(ctx)
				if err != nil {
					return err
				}
				fmt.Fprintf(os.Stderr, "reverted daemon netboot file to config default %q\n", st.ActiveBootFile)
				printNetbootStatus(st)
				return nil
			},
		},
		{
			Name:  "serve",
			Usage: "run only the BOOTP/DHCP netboot server in the foreground",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "listen", Aliases: []string{"l"}, Usage: "UDP listen address, e.g. 0.0.0.0:67"},
				&cli.StringFlag{Name: "interface", Aliases: []string{"i"}, Usage: "network interface to bind (Linux SO_BINDTODEVICE), e.g. eth0"},
				&cli.StringFlag{Name: "server-ip", Aliases: []string{"s"}, Usage: "server / TFTP IPv4 address (siaddr), e.g. 192.168.1.10"},
				&cli.StringFlag{Name: "netmask", Usage: "subnet mask sent to clients, e.g. 255.255.255.0"},
				&cli.StringFlag{Name: "range-start", Usage: "first IPv4 address in dynamic pool"},
				&cli.StringFlag{Name: "range-end", Usage: "last IPv4 address in dynamic pool"},
				&cli.DurationFlag{Name: "lease-time", Usage: "DHCP lease duration, e.g. 10m"},
				&cli.StringFlag{Name: "boot-file", Aliases: []string{"f"}, Usage: "boot filename advertised to BOOTP/DHCP clients"},
				&cli.BoolFlag{Name: "log-packets", Usage: "log ignored and informational BOOTP/DHCP packets"},
			},
			Action: func(ctx context.Context, c *cli.Command) error {
				cfg, ok := cmd.ConfigConfig(ctx)
				if !ok {
					return fmt.Errorf("config not loaded")
				}
				nbCfg := applyNetbootFlags(cfg.Netboot, c)
				srv, err := bootpd.New(nbCfg)
				if err != nil {
					return err
				}
				return srv.ListenAndServe(ctx)
			},
		},
	},
}

func applyNetbootFlags(nb config.NetbootConfig, c *cli.Command) config.NetbootConfig {
	if c.IsSet("listen") {
		nb.Listen = c.String("listen")
	}
	if c.IsSet("interface") {
		nb.Interface = c.String("interface")
	}
	if c.IsSet("server-ip") {
		nb.ServerIP = c.String("server-ip")
	}
	if c.IsSet("netmask") {
		nb.Netmask = c.String("netmask")
	}
	if c.IsSet("range-start") {
		nb.RangeStart = c.String("range-start")
	}
	if c.IsSet("range-end") {
		nb.RangeEnd = c.String("range-end")
	}
	if c.IsSet("lease-time") {
		nb.LeaseTime = config.Duration{Duration: c.Duration("lease-time")}
	}
	if c.IsSet("boot-file") {
		nb.BootFile = c.String("boot-file")
	}
	if c.IsSet("log-packets") {
		nb.LogPackets = c.Bool("log-packets")
	}
	return nb
}

func netbootRunsWithDaemon(nb config.NetbootConfig, force, disable bool) bool {
	if disable {
		return false
	}
	return force || nb.Enabled
}

func printNetbootStatus(st bootpd.Status) {
	source := "config"
	if st.Overridden {
		if st.TempFile {
			source = "override (temporary upload)"
		} else {
			source = "override (tftp)"
		}
	}
	iface := st.Interface
	if iface == "" {
		iface = "(any)"
	}
	fmt.Printf("running:      %t\n", st.Running)
	fmt.Printf("listen:       %s (interface: %s)\n", st.Listen, iface)
	fmt.Printf("server_ip:    %s/%s\n", st.ServerIP, st.Netmask)
	fmt.Printf("range:        %s - %s (lease %ds)\n", st.RangeStart, st.RangeEnd, st.LeaseSeconds)
	fmt.Printf("active_file:  %s [%s]\n", st.ActiveBootFile, source)
	fmt.Printf("config_file:  %s\n", st.ConfigBootFile)
	fmt.Printf("stats:        requests=%d replies=%d errors=%d\n", st.Stats.Requests, st.Stats.Replies, st.Stats.Errors)
	if len(st.Leases) > 0 {
		fmt.Println("leases:")
		for _, l := range st.Leases {
			fmt.Printf("  %s  %-15s  file=%q  last=%s\n", l.MAC, l.IP, l.BootFile, l.LastSeen.Format(time.RFC3339))
		}
	}
}
