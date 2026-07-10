package seriald

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/modem/xmodem"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/modem/ymodem"
)

type managedPortReadWriter struct {
	ctx         context.Context
	port        *ManagedPort
	updates     <-chan []byte
	unsubscribe func()
	buf         []byte
}

func (rw *managedPortReadWriter) Close() error {
	if rw.unsubscribe != nil {
		rw.unsubscribe()
		rw.unsubscribe = nil
	}
	return nil
}

func (rw *managedPortReadWriter) Read(out []byte) (int, error) {
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()

	for len(rw.buf) == 0 {
		select {
		case <-rw.ctx.Done():
			return 0, rw.ctx.Err()
		case chunk, ok := <-rw.updates:
			if !ok {
				return 0, io.EOF
			}
			rw.buf = append(rw.buf, chunk...)
		case <-tick.C:
			if !rw.port.Status().Connected {
				return 0, errors.New("serial port is disconnected")
			}
		}
	}

	n := copy(out, rw.buf)
	copy(rw.buf, rw.buf[n:])
	rw.buf = rw.buf[:len(rw.buf)-n]
	return n, nil
}

func (rw *managedPortReadWriter) Write(data []byte) (int, error) {
	return rw.port.Write(data)
}

func (p *ManagedPort) openTransfer(ctx context.Context) (*managedPortReadWriter, error) {
	if p.ReadOnly() {
		return nil, errors.New("serial port is configured read-only")
	}
	if !p.BeginConsole() {
		return nil, errors.New("serial port already has an active writable console or transfer")
	}
	if !p.Status().Connected {
		p.EndConsole()
		return nil, errors.New("serial port is disconnected")
	}

	updates, unsubscribe := p.Subscribe()
	return &managedPortReadWriter{
		ctx:         ctx,
		port:        p,
		updates:     updates,
		unsubscribe: unsubscribe,
	}, nil
}

func (p *ManagedPort) XModemSend(ctx context.Context, data []byte, oneK bool, progress func(int)) error {
	rw, err := p.openTransfer(ctx)
	if err != nil {
		return err
	}
	defer p.EndConsole()
	defer rw.Close()

	if progress == nil {
		progress = func(int) {}
	}
	if oneK {
		return xmodem.ModemSend1K(rw, data, progress)
	}
	return xmodem.ModemSend(rw, data, progress)
}

func (p *ManagedPort) XModemReceive(ctx context.Context) ([]byte, error) {
	rw, err := p.openTransfer(ctx)
	if err != nil {
		return nil, err
	}
	defer p.EndConsole()
	defer rw.Close()

	data, err := xmodem.ModemReceive(rw)
	if err != nil {
		return nil, fmt.Errorf("xmodem receive: %w", err)
	}
	return data, nil
}

func (p *ManagedPort) YModemSend(ctx context.Context, data []byte, filename string) error {
	rw, err := p.openTransfer(ctx)
	if err != nil {
		return err
	}
	defer p.EndConsole()
	defer rw.Close()

	return ymodem.ModemSend(rw, data, filename)
}

func (p *ManagedPort) YModemReceive(ctx context.Context) (string, []byte, error) {
	rw, err := p.openTransfer(ctx)
	if err != nil {
		return "", nil, err
	}
	defer p.EndConsole()
	defer rw.Close()

	filename, data, err := ymodem.ModemReceive(rw)
	if err != nil {
		return "", nil, fmt.Errorf("ymodem receive: %w", err)
	}
	return filename, data, nil
}
