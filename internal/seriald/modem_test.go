package seriald

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"go.bug.st/serial"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/modemcmd"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/modem/xmodem"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/modem/ymodem"
)

type modemTestPort struct {
	serial.Port
	conn  net.Conn
	owner *ManagedPort
}

func (p *modemTestPort) Write(data []byte) (int, error) {
	p.owner.mu.RLock()
	ready := p.owner.transferLeaseID != 0 && len(p.owner.subs) != 0
	p.owner.mu.RUnlock()
	if !ready {
		return 0, fmt.Errorf("UART write without exclusive transfer and subscribed reader")
	}
	return p.conn.Write(data)
}

func TestSendCommandsCaptureImmediateHandshake(t *testing.T) {
	for _, protocol := range []string{"xmodem", "ymodem"} {
		t.Run(protocol, func(t *testing.T) {
			host, device := net.Pipe()
			defer host.Close()
			defer device.Close()
			deadline := time.Now().Add(3 * time.Second)
			_ = host.SetDeadline(deadline)
			_ = device.SetDeadline(deadline)
			ctx, cancel := context.WithDeadline(context.Background(), deadline)
			defer cancel()
			port := newTestManagedPort(t.TempDir(), false)
			port.port = &modemTestPort{conn: host, owner: port}
			port.connected = true
			go func() {
				buf := make([]byte, 4096)
				for {
					n, err := host.Read(buf)
					if n > 0 {
						port.broadcast(buf[:n])
					}
					if err != nil {
						return
					}
				}
			}()
			data := bytes.Repeat([]byte("firmware"), 137)
			commands := modemcmd.Commands{PreSend: "load", PostSend: "go"}
			deviceDone := make(chan error, 1)
			go func() {
				readCommand := func(want string) error {
					buf := make([]byte, len(want))
					if _, err := io.ReadFull(device, buf); err != nil {
						return err
					}
					if string(buf) != want {
						return fmt.Errorf("UART command = %q, want %q", buf, want)
					}
					return nil
				}
				if err := readCommand("load\r"); err != nil {
					deviceDone <- err
					return
				}
				var output []byte
				var err error
				if protocol == "xmodem" {
					output, err = xmodem.ModemReceive(device)
				} else {
					var name string
					name, output, err = ymodem.ModemReceive(device)
					if err == nil && name != "image.bin" {
						err = fmt.Errorf("remote filename = %q", name)
					}
				}
				if err == nil && (len(output) < len(data) || !bytes.Equal(output[:len(data)], data)) {
					err = fmt.Errorf("received firmware mismatch")
				}
				if err == nil {
					err = readCommand("go\r")
				}
				deviceDone <- err
			}()
			lease, err := port.AcquireTransfer(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Release()
			if protocol == "xmodem" {
				err = lease.XModemSendWithCommands(ctx, data, true, commands, nil)
			} else {
				err = lease.YModemSendWithCommands(ctx, data, "image.bin", commands, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := <-deviceDone; err != nil {
				t.Fatal(err)
			}
			lease.Release()
			if port.TransferActive() {
				t.Fatal("UART remained locked after release")
			}
		})
	}
}
