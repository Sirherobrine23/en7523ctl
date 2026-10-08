package seriald

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/modemcmd"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/modem/xmodem"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/modem/ymodem"
)

type TransferProgress func(transferred, total int64)

type managedPortReadWriter struct {
	ctx         context.Context
	lease       *TransferLease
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
			return 0, context.Cause(rw.ctx)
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
	select {
	case <-rw.ctx.Done():
		return 0, context.Cause(rw.ctx)
	default:
		return rw.lease.Write(data)
	}
}

func (l *TransferLease) openTransfer(ctx context.Context) (*managedPortReadWriter, error) {
	if l == nil || l.port == nil {
		return nil, errors.New("invalid serial transfer lease")
	}
	if !l.active() {
		if cause := context.Cause(l.Context()); cause != nil {
			return nil, cause
		}
		return nil, errors.New("serial transfer lease is no longer active")
	}
	if !l.port.Status().Connected {
		return nil, errors.New("serial port is disconnected")
	}

	transferCtx, cancel := context.WithCancelCause(l.Context())
	stop := context.AfterFunc(ctx, func() { cancel(context.Cause(ctx)) })
	updates, unsubscribe := l.port.Subscribe()
	return &managedPortReadWriter{
		ctx:     transferCtx,
		lease:   l,
		port:    l.port,
		updates: updates,
		unsubscribe: func() {
			stop()
			cancel(context.Canceled)
			unsubscribe()
		},
	}, nil
}

func normalizeProgress(progress TransferProgress) TransferProgress {
	if progress == nil {
		return func(int64, int64) {}
	}
	return progress
}

func (p *ManagedPort) XModemSend(ctx context.Context, data []byte, oneK bool, progress TransferProgress) error {
	lease, err := p.AcquireTransfer(ctx)
	if err != nil {
		return err
	}
	defer lease.Release()
	return lease.XModemSend(ctx, data, oneK, progress)
}

func (l *TransferLease) XModemSend(ctx context.Context, data []byte, oneK bool, progress TransferProgress) error {
	return l.XModemSendWithCommands(ctx, data, oneK, modemcmd.Commands{}, progress)
}

func (l *TransferLease) XModemSendWithCommands(ctx context.Context, data []byte, oneK bool, commands modemcmd.Commands, progress TransferProgress) error {
	rw, err := l.openTransfer(ctx)
	if err != nil {
		return err
	}
	defer rw.Close()
	progress = normalizeProgress(progress)
	callback := func(state xmodem.Progress) { progress(state.Bytes, state.Total) }
	return commands.Run(rw.ctx, rw, func() error {
		if oneK {
			return xmodem.ModemSend1KWithProgress(rw, data, callback)
		}
		return xmodem.ModemSendWithProgress(rw, data, callback)
	})
}

func (p *ManagedPort) XModemReceive(ctx context.Context, progress TransferProgress) ([]byte, error) {
	lease, err := p.AcquireTransfer(ctx)
	if err != nil {
		return nil, err
	}
	defer lease.Release()
	return lease.XModemReceive(ctx, progress)
}

func (l *TransferLease) XModemReceive(ctx context.Context, progress TransferProgress) ([]byte, error) {
	rw, err := l.openTransfer(ctx)
	if err != nil {
		return nil, err
	}
	defer rw.Close()
	progress = normalizeProgress(progress)
	data, err := xmodem.ModemReceiveWithProgress(rw, func(state xmodem.Progress) {
		progress(state.Bytes, state.Total)
	})
	if err != nil {
		return nil, fmt.Errorf("xmodem receive: %w", err)
	}
	return data, nil
}

func (p *ManagedPort) YModemSend(ctx context.Context, data []byte, filename string, progress TransferProgress) error {
	lease, err := p.AcquireTransfer(ctx)
	if err != nil {
		return err
	}
	defer lease.Release()
	return lease.YModemSend(ctx, data, filename, progress)
}

func (l *TransferLease) YModemSend(ctx context.Context, data []byte, filename string, progress TransferProgress) error {
	return l.YModemSendWithCommands(ctx, data, filename, modemcmd.Commands{}, progress)
}

func (l *TransferLease) YModemSendWithCommands(ctx context.Context, data []byte, filename string, commands modemcmd.Commands, progress TransferProgress) error {
	rw, err := l.openTransfer(ctx)
	if err != nil {
		return err
	}
	defer rw.Close()
	progress = normalizeProgress(progress)
	return commands.Run(rw.ctx, rw, func() error {
		return ymodem.ModemSendWithProgress(rw, data, filename, func(state ymodem.Progress) {
			progress(state.Bytes, state.Total)
		})
	})
}

func (p *ManagedPort) YModemReceive(ctx context.Context, progress TransferProgress) (string, []byte, error) {
	lease, err := p.AcquireTransfer(ctx)
	if err != nil {
		return "", nil, err
	}
	defer lease.Release()
	return lease.YModemReceive(ctx, progress)
}

func (l *TransferLease) YModemReceive(ctx context.Context, progress TransferProgress) (string, []byte, error) {
	rw, err := l.openTransfer(ctx)
	if err != nil {
		return "", nil, err
	}
	defer rw.Close()
	progress = normalizeProgress(progress)
	filename, data, err := ymodem.ModemReceiveWithProgress(rw, func(state ymodem.Progress) {
		progress(state.Bytes, state.Total)
	})
	if err != nil {
		return "", nil, fmt.Errorf("ymodem receive: %w", err)
	}
	return filename, data, nil
}

// ConsoleLease modem helpers are retained for the SSH console command-mode API.
// The console itself is shared; starting a modem operation acquires the port's
// exclusive transfer lock for only the duration of that operation.
func (l *ConsoleLease) XModemSend(ctx context.Context, data []byte, oneK bool, progress TransferProgress) error {
	ctx, cancel, err := l.transferContext(ctx)
	if err != nil {
		return err
	}
	defer cancel(context.Canceled)
	return l.port.XModemSend(ctx, data, oneK, progress)
}

func (l *ConsoleLease) XModemReceive(ctx context.Context, progress TransferProgress) ([]byte, error) {
	ctx, cancel, err := l.transferContext(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel(context.Canceled)
	return l.port.XModemReceive(ctx, progress)
}

func (l *ConsoleLease) YModemSend(ctx context.Context, data []byte, filename string, progress TransferProgress) error {
	ctx, cancel, err := l.transferContext(ctx)
	if err != nil {
		return err
	}
	defer cancel(context.Canceled)
	return l.port.YModemSend(ctx, data, filename, progress)
}

func (l *ConsoleLease) YModemReceive(ctx context.Context, progress TransferProgress) (string, []byte, error) {
	ctx, cancel, err := l.transferContext(ctx)
	if err != nil {
		return "", nil, err
	}
	defer cancel(context.Canceled)
	return l.port.YModemReceive(ctx, progress)
}

func (l *ConsoleLease) transferContext(ctx context.Context) (context.Context, context.CancelCauseFunc, error) {
	if l == nil || l.port == nil {
		return nil, nil, errors.New("invalid serial console session")
	}
	if !l.active() {
		if cause := context.Cause(l.Context()); cause != nil {
			return nil, nil, cause
		}
		return nil, nil, errors.New("serial console session is no longer active")
	}
	merged, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(l.Context(), func() { cancel(context.Cause(l.Context())) })
	return merged, func(err error) {
		stop()
		cancel(err)
	}, nil
}
