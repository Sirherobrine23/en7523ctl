package seriald

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.bug.st/serial"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
)

type PortStatus struct {
	Name           string
	Device         string
	LogFile        string
	GlobalLogFile  string
	Connected      bool
	ReadOnly       bool
	ConsoleActive  bool // Deprecated compatibility alias for TransferActive.
	TransferActive bool
	Baud           int
	LastError      string
	LastChange     time.Time
	BytesRead      uint64
}

var (
	// ErrTransferBusy is returned when an interactive writer attempts to use a
	// UART while XMODEM/YMODEM owns the port. Interactive console sessions are
	// otherwise intentionally shared.
	ErrTransferBusy = errors.New("serial port is locked by an active XMODEM/YMODEM transfer")

	// Deprecated compatibility errors. Console sessions are no longer exclusive.
	ErrConsoleBusy      = ErrTransferBusy
	ErrConsoleTakenOver = errors.New("serial console takeover is no longer used")
)

type ConsoleLease struct {
	port   *ManagedPort
	ctx    context.Context
	cancel context.CancelCauseFunc
	once   sync.Once
}

// TransferLease exclusively owns the UART for the duration of a modem
// transfer. Normal interactive writes remain shared whenever no transfer is
// active.
type TransferLease struct {
	port   *ManagedPort
	id     uint64
	ctx    context.Context
	cancel context.CancelCauseFunc
	once   sync.Once
}

func (l *ConsoleLease) Context() context.Context {
	if l == nil || l.ctx == nil {
		return context.Background()
	}
	return l.ctx
}

func (l *ConsoleLease) Release() {
	if l == nil || l.port == nil {
		return
	}
	l.once.Do(func() {
		l.cancel(context.Canceled)
	})
}

func (l *TransferLease) Context() context.Context {
	if l == nil || l.ctx == nil {
		return context.Background()
	}
	return l.ctx
}

func (l *TransferLease) Release() {
	if l == nil || l.port == nil {
		return
	}
	l.once.Do(func() {
		p := l.port
		// Serialize the state transition with actual UART writes so a normal
		// writer cannot slip into the final transfer frame.
		p.writeMu.Lock()
		p.mu.Lock()
		if p.transferLeaseID == l.id {
			p.transferLeaseID = 0
			p.transferCancel = nil
		}
		p.mu.Unlock()
		p.writeMu.Unlock()
		l.cancel(context.Canceled)
	})
}

type ManagedPort struct {
	cfg     config.SerialPort
	logDir  string
	ring    *ByteRing
	unified *unifiedGlobalLog

	showUartLog   bool
	uartPrintChan chan []byte

	mu              sync.RWMutex
	writeMu         sync.Mutex
	transferLeaseID uint64
	transferSeq     uint64
	transferCancel  context.CancelCauseFunc
	port            serial.Port
	device          string
	connected       bool
	lastError       string
	lastChange      time.Time
	bytesRead       uint64
	currentLog      string
	globalLog       string
	subs            map[chan []byte]struct{}
}

type Hub struct {
	ports   map[string]*ManagedPort
	delay   time.Duration
	unified *unifiedGlobalLog
}

func NewHub(cfg config.DaemonConfig, showUartLog bool) (*Hub, error) {
	h := &Hub{
		ports: make(map[string]*ManagedPort),
		delay: cfg.ReconnectDelay.Duration,
	}
	if cfg.UnifiedGlobalLogFile != "" {
		path := formatDaemonLogFile(cfg.UnifiedGlobalLogFile, time.Now())
		if !filepath.IsAbs(path) {
			path = filepath.Join(cfg.LogDir, path)
		}
		unified, err := newUnifiedGlobalLog(path, func(openedPath string) {
			log.Printf("serial unified_global_log=%s", openedPath)
		})
		if err != nil {
			return nil, fmt.Errorf("open unified serial global log: %w", err)
		}
		h.unified = unified
	}

	for _, pc := range cfg.Ports {
		if pc.Name == "" || pc.Device == "" {
			return nil, errors.New("every serial port requires name and device")
		}
		if _, exists := h.ports[pc.Name]; exists {
			return nil, fmt.Errorf("duplicate serial name %q", pc.Name)
		}
		h.ports[pc.Name] = &ManagedPort{
			cfg:         pc,
			logDir:      cfg.LogDir,
			ring:        NewByteRing(cfg.RingBytes),
			device:      pc.Device,
			subs:        make(map[chan []byte]struct{}),
			showUartLog: showUartLog,
			unified:     h.unified,
		}
		if showUartLog {
			h.ports[pc.Name].uartPrintChan = make(chan []byte, 100)
		}
	}
	return h, nil
}

func (h *Hub) Run(ctx context.Context) {
	for _, p := range h.ports {
		if p.showUartLog && p.uartPrintChan != nil {
			go p.printLog(ctx)
		}
		go p.run(ctx, h.delay)
	}
}

func (h *Hub) Names() []string {
	out := make([]string, 0, len(h.ports))
	for name := range h.ports {
		out = append(out, name)
	}
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func (h *Hub) Port(name string) (*ManagedPort, bool) { p, ok := h.ports[name]; return p, ok }

func (h *Hub) UnifiedGlobalLogFile() string {
	if h == nil || h.unified == nil {
		return ""
	}
	return h.unified.Path()
}

// CopyUnifiedGlobalLog copies the daemon-wide annotated UART log to dst. When
// tailBytes is positive, only the final tailBytes bytes are copied.
func (h *Hub) CopyUnifiedGlobalLog(dst io.Writer, tailBytes int64) error {
	if h == nil || h.unified == nil || h.unified.Path() == "" {
		return errors.New("unified serial global log is disabled")
	}
	return copyLogPath(dst, h.unified.Path(), tailBytes, "unified serial global log has not been created yet")
}

// CopyUnifiedGlobalLogCompose copies the daemon-wide NDJSON UART log rendered
// in a Docker Compose-like display format: "<port> | <line>".
func (h *Hub) CopyUnifiedGlobalLogCompose(dst io.Writer, tailBytes int64) error {
	if h == nil || h.unified == nil || h.unified.Path() == "" {
		return errors.New("unified serial global log is disabled")
	}
	return copyUnifiedLogComposePath(dst, h.unified.Path(), tailBytes)
}

func (h *Hub) SubscribeUnifiedGlobalLog() (<-chan []byte, func(), error) {
	if h == nil || h.unified == nil {
		return nil, nil, errors.New("unified serial global log is disabled")
	}
	ch, unsubscribe := h.unified.Subscribe()
	return ch, unsubscribe, nil
}

func (p *ManagedPort) Status() PortStatus {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return PortStatus{
		Name:           p.cfg.Name,
		Device:         p.device,
		LogFile:        p.currentLog,
		GlobalLogFile:  p.globalLog,
		Connected:      p.connected,
		ReadOnly:       p.cfg.ReadOnly,
		ConsoleActive:  p.transferLeaseID != 0,
		TransferActive: p.transferLeaseID != 0,
		Baud:           p.cfg.Baud,
		LastError:      p.lastError,
		LastChange:     p.lastChange,
		BytesRead:      p.bytesRead,
	}
}

func (p *ManagedPort) Snapshot() []byte  { return p.ring.Bytes() }
func (p *ManagedPort) Tail(n int) []byte { return p.ring.Tail(n) }
func (p *ManagedPort) Cursor() uint64    { return p.ring.Cursor() }
func (p *ManagedPort) ReadOnly() bool    { return p.cfg.ReadOnly }

// ReadSince returns UART bytes beginning at an absolute monotonic cursor.
// Consumers can persist the returned next cursor and pass it into a later call
// to receive only new bytes.
func (p *ManagedPort) ReadSince(cursor uint64, max int) (data []byte, next uint64, truncated bool) {
	return p.ring.ReadSince(cursor, max)
}

// WaitReadSince waits for at least one byte after cursor, until timeout or
// context cancellation. It still returns immediately if data is already in the
// ring.
func (p *ManagedPort) WaitReadSince(ctx context.Context, cursor uint64, max int, timeout time.Duration) (data []byte, next uint64, truncated bool, err error) {
	updates, unsubscribe := p.Subscribe()
	defer unsubscribe()

	if data, next, truncated = p.ReadSince(cursor, max); len(data) > 0 || truncated || timeout <= 0 {
		return data, next, truncated, nil
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, cursor, false, context.Cause(ctx)
		case <-timer.C:
			data, next, truncated = p.ReadSince(cursor, max)
			return data, next, truncated, nil
		case _, ok := <-updates:
			if !ok {
				return nil, cursor, false, io.EOF
			}
			if data, next, truncated = p.ReadSince(cursor, max); len(data) > 0 || truncated {
				return data, next, truncated, nil
			}
		}
	}
}

// AcquireConsole creates a per-session lifetime context. Console sessions are
// deliberately non-exclusive: many WebSocket/SSH/MCP clients may write to the
// same UART. The takeover argument is retained for source compatibility and is
// intentionally ignored.
func (p *ManagedPort) AcquireConsole(parent context.Context, takeover bool) (*ConsoleLease, error) {
	if p.ReadOnly() {
		return nil, errors.New("serial port is configured read-only")
	}
	_ = takeover
	ctx, cancel := context.WithCancelCause(parent)
	return &ConsoleLease{port: p, ctx: ctx, cancel: cancel}, nil
}

// AcquireTransfer exclusively locks a UART for XMODEM/YMODEM. The transition
// is serialized with p.Write so once this function returns no interactive
// bytes can be inserted between protocol frames.
func (p *ManagedPort) AcquireTransfer(parent context.Context) (*TransferLease, error) {
	if p.ReadOnly() {
		return nil, errors.New("serial port is configured read-only")
	}
	ctx, cancel := context.WithCancelCause(parent)

	p.writeMu.Lock()
	p.mu.Lock()
	if p.transferLeaseID != 0 {
		p.mu.Unlock()
		p.writeMu.Unlock()
		cancel(ErrTransferBusy)
		return nil, ErrTransferBusy
	}
	p.transferSeq++
	id := p.transferSeq
	p.transferLeaseID = id
	p.transferCancel = cancel
	p.mu.Unlock()
	p.writeMu.Unlock()

	return &TransferLease{port: p, id: id, ctx: ctx, cancel: cancel}, nil
}

func (p *ManagedPort) TransferActive() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.transferLeaseID != 0
}

// ConsoleActive is retained for callers compiled against the old API. It now
// reports the only exclusive state that remains: an active modem transfer.
func (p *ManagedPort) ConsoleActive() bool { return p.TransferActive() }

func (l *ConsoleLease) active() bool {
	return l != nil && l.port != nil && l.Context().Err() == nil
}

// Write sends bytes from a shared interactive console. It fails only while a
// modem transfer owns the UART (or for the usual read-only/disconnected cases).
func (l *ConsoleLease) Write(data []byte) (int, error) {
	if l == nil || l.port == nil {
		return 0, errors.New("invalid serial console lease")
	}
	if !l.active() {
		if cause := context.Cause(l.Context()); cause != nil {
			return 0, cause
		}
		return 0, errors.New("serial console session is no longer active")
	}
	return l.port.Write(data)
}

func (l *TransferLease) active() bool {
	if l == nil || l.port == nil || l.Context().Err() != nil {
		return false
	}
	l.port.mu.RLock()
	defer l.port.mu.RUnlock()
	return l.port.transferLeaseID == l.id
}

// Write sends bytes as the exclusive modem-transfer owner.
func (l *TransferLease) Write(data []byte) (int, error) {
	if l == nil || l.port == nil {
		return 0, errors.New("invalid serial transfer lease")
	}
	p := l.port
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if !l.active() {
		if cause := context.Cause(l.Context()); cause != nil {
			return 0, cause
		}
		return 0, errors.New("serial transfer lease is no longer active")
	}
	p.mu.RLock()
	port, connected, ro := p.port, p.connected, p.cfg.ReadOnly
	p.mu.RUnlock()
	if ro {
		return 0, errors.New("serial port is read-only")
	}
	if !connected || port == nil {
		return 0, errors.New("serial port is disconnected")
	}
	return port.Write(data)
}

// CopyLog copies the current per-boot UART log to dst. When tailBytes is
// positive, only the final tailBytes bytes are copied. A zero value copies the
// whole log.
func (p *ManagedPort) CopyLog(dst io.Writer, tailBytes int64) error {
	p.mu.RLock()
	path := p.currentLog
	p.mu.RUnlock()
	return copyLogPath(dst, path, tailBytes, "serial boot log has not been created yet")
}

// CopyGlobalLog copies the append-only UART log containing every byte received
// across boots, content-based splits, disconnects, and daemon restarts.
func (p *ManagedPort) CopyGlobalLog(dst io.Writer, tailBytes int64) error {
	p.mu.RLock()
	path := p.globalLog
	p.mu.RUnlock()
	return copyLogPath(dst, path, tailBytes, "serial global log has not been created yet")
}

func copyLogPath(dst io.Writer, path string, tailBytes int64, emptyMessage string) error {
	if path == "" {
		return errors.New(emptyMessage)
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New(emptyMessage)
		}
		return err
	}
	defer f.Close()
	if tailBytes > 0 {
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if info.Size() > tailBytes {
			if _, err := f.Seek(-tailBytes, io.SeekEnd); err != nil {
				return err
			}
		}
	}
	_, err = io.Copy(dst, f)
	return err
}

func copyUnifiedLogComposePath(dst io.Writer, path string, tailBytes int64) error {
	if path == "" {
		return errors.New("unified serial global log has not been created yet")
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("unified serial global log has not been created yet")
		}
		return err
	}
	defer f.Close()

	discardPartial := false
	if tailBytes > 0 {
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if info.Size() > tailBytes {
			if _, err := f.Seek(-tailBytes, io.SeekEnd); err != nil {
				return err
			}
			discardPartial = true
		}
	}

	reader := bufio.NewReader(f)
	if discardPartial {
		if _, err := reader.ReadBytes('\n'); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
	}
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			rendered, renderErr := RenderUnifiedGlobalLogCompose(line)
			if renderErr != nil {
				return renderErr
			}
			if _, writeErr := dst.Write(rendered); writeErr != nil {
				return writeErr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (p *ManagedPort) Subscribe() (<-chan []byte, func()) {
	ch := make(chan []byte, 64)
	p.mu.Lock()
	p.subs[ch] = struct{}{}
	p.mu.Unlock()
	return ch, func() {
		p.mu.Lock()
		if _, ok := p.subs[ch]; ok {
			delete(p.subs, ch)
			close(ch)
		}
		p.mu.Unlock()
	}
}

func (p *ManagedPort) Write(data []byte) (int, error) {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	p.mu.RLock()
	port, connected, ro, transferActive := p.port, p.connected, p.cfg.ReadOnly, p.transferLeaseID != 0
	p.mu.RUnlock()
	if ro {
		return 0, errors.New("serial port is read-only")
	}
	if transferActive {
		return 0, ErrTransferBusy
	}
	if !connected || port == nil {
		return 0, errors.New("serial port is disconnected")
	}
	return port.Write(data)
}

func OpenPort(cfg config.SerialPort) (serial.Port, string, error) {
	device, err := resolveDevice(cfg.Device)
	if err != nil {
		return nil, "", err
	}
	mode, err := serialMode(cfg)
	if err != nil {
		return nil, "", err
	}
	port, err := serial.Open(device, mode)
	if err != nil {
		return nil, "", err
	}
	if err := port.SetReadTimeout(cfg.ReadTimeout.Duration); err != nil {
		_ = port.Close()
		return nil, "", fmt.Errorf("set read timeout: %w", err)
	}
	return port, device, nil
}

func (p *ManagedPort) run(ctx context.Context, delay time.Duration) {
	for {
		if ctx.Err() != nil {
			return
		}
		port, device, err := OpenPort(p.cfg)
		if err != nil {
			p.setDisconnected(err)
			if !sleepContext(ctx, delay) {
				return
			}
			continue
		}
		p.setConnected(port, device)
		log.Printf("serial port=%q serial_device=%q device=%q connected baud=%d", p.cfg.Name, serialDeviceID(device), device, p.cfg.Baud)
		err = p.readLoop(ctx, port, device)
		p.detachPort(port, err)
		_ = port.Close()
		if ctx.Err() != nil {
			return
		}
		log.Printf("serial port=%q serial_device=%q device=%q disconnected error=%q", p.cfg.Name, serialDeviceID(device), device, err)
		if !sleepContext(ctx, delay) {
			return
		}
	}
}

func (p *ManagedPort) printLog(ctx context.Context) {
	var buf []byte

	for {
		var chunk []byte
		select {
		case <-ctx.Done():
			return
		case data, ok := <-p.uartPrintChan:
			if !ok {
				return
			}
			chunk = data
		}
		buf = append(buf, chunk...)
		for {
			bef, aft, found := bytes.Cut(buf, []byte("\n"))
			if !found {
				break
			}
			buf = aft

			bef = bytes.TrimSuffix(bef, []byte("\r"))
			st := p.Status()
			log.Printf("uart port=%q serial_device=%q device=%q data=%q", st.Name, serialDeviceID(st.Device), st.Device, bef)
		}
	}
}

func (p *ManagedPort) readLoop(ctx context.Context, port serial.Port, device string) error {
	logFile, err := newSerialLogWriter(p, device, time.Now())
	if err != nil {
		return err
	}
	defer logFile.Close()
	buf := make([]byte, 4096)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, err := port.Read(buf)
		if n > 0 {
			chunk := append([]byte(nil), buf[:n]...)
			if p.showUartLog && p.uartPrintChan != nil {
				p.uartPrintChan <- chunk
			}
			_, _ = p.ring.Write(chunk)
			if _, werr := logFile.Write(chunk); werr != nil {
				return fmt.Errorf("write serial logs: %w", werr)
			}
			p.broadcast(chunk)
			p.mu.Lock()
			p.bytesRead += uint64(n)
			p.mu.Unlock()
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if errors.Is(err, io.EOF) {
			return err
		}
	}
}

func (p *ManagedPort) broadcast(chunk []byte) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for ch := range p.subs {
		copyChunk := append([]byte(nil), chunk...)
		select {
		case ch <- copyChunk:
		default:
		}
	}
}

func (p *ManagedPort) detachPort(port serial.Port, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.port == port {
		p.port = nil
		p.connected = false
		p.lastChange = time.Now()
		if err != nil {
			p.lastError = err.Error()
		}
	}
}

func (p *ManagedPort) setConnected(port serial.Port, device string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.port, p.device, p.connected, p.lastError, p.lastChange = port, device, true, "", time.Now()
}

func (p *ManagedPort) setDisconnected(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.port, p.connected, p.lastChange = nil, false, time.Now()
	if err != nil {
		p.lastError = err.Error()
	}
}

func (p *ManagedPort) Close() (err error) {
	defer func() {
		if err2 := recover(); err2 != nil {
			switch v := err2.(type) {
			case error:
				err = v
			case fmt.Stringer:
				err = fmt.Errorf("recovery panic: %s", err2)
			default:
				err = fmt.Errorf("recovery panic: %v", err2)
			}
		}
	}()

	if err = p.port.Close(); err != nil {
		return err
	}

	if p.showUartLog && p.uartPrintChan != nil {
		close(p.uartPrintChan)
	}

	for ch := range p.subs {
		if ch != nil {
			close(ch)
		}
		delete(p.subs, ch)
	}

	return nil
}

func resolveDevice(pattern string) (string, error) {
	if !strings.ContainsAny(pattern, "*?[") {
		if _, err := os.Stat(pattern); err != nil {
			return "", err
		}
		return pattern, nil
	}
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return "", err
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("no device matches %q", pattern)
	}
	return matches[0], nil
}

func serialMode(cfg config.SerialPort) (*serial.Mode, error) {
	mode := &serial.Mode{BaudRate: cfg.Baud, DataBits: cfg.DataBits}
	switch strings.ToLower(cfg.Parity) {
	case "", "none", "n":
		mode.Parity = serial.NoParity
	case "odd", "o":
		mode.Parity = serial.OddParity
	case "even", "e":
		mode.Parity = serial.EvenParity
	case "mark", "m":
		mode.Parity = serial.MarkParity
	case "space", "s":
		mode.Parity = serial.SpaceParity
	default:
		return nil, fmt.Errorf("unsupported parity %q", cfg.Parity)
	}
	switch cfg.StopBits {
	case 1:
		mode.StopBits = serial.OneStopBit
	case 2:
		mode.StopBits = serial.TwoStopBits
	default:
		return nil, fmt.Errorf("unsupported stop_bits %d", cfg.StopBits)
	}
	return mode, nil
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
