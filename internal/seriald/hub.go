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
	Name          string
	Device        string
	LogFile       string
	GlobalLogFile string
	Connected     bool
	ReadOnly      bool
	ConsoleActive bool
	Baud          int
	LastError     string
	LastChange    time.Time
	BytesRead     uint64
}

var (
	ErrConsoleBusy      = errors.New("serial port already has an active writable console or transfer")
	ErrConsoleTakenOver = errors.New("serial console was transferred to another session")
)

type ConsoleLease struct {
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
		p := l.port
		p.mu.Lock()
		if p.consoleLeaseID == l.id {
			p.consoleLeaseID = 0
			p.consoleCancel = nil
		}
		p.mu.Unlock()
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

	mu             sync.RWMutex
	writeMu        sync.Mutex
	consoleLeaseID uint64
	consoleSeq     uint64
	consoleCancel  context.CancelCauseFunc
	port           serial.Port
	device         string
	connected      bool
	lastError      string
	lastChange     time.Time
	bytesRead      uint64
	currentLog     string
	globalLog      string
	subs           map[chan []byte]struct{}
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
		Name:          p.cfg.Name,
		Device:        p.device,
		LogFile:       p.currentLog,
		GlobalLogFile: p.globalLog,
		Connected:     p.connected,
		ReadOnly:      p.cfg.ReadOnly,
		ConsoleActive: p.consoleLeaseID != 0,
		Baud:          p.cfg.Baud,
		LastError:     p.lastError,
		LastChange:    p.lastChange,
		BytesRead:     p.bytesRead,
	}
}

func (p *ManagedPort) Snapshot() []byte  { return p.ring.Bytes() }
func (p *ManagedPort) Tail(n int) []byte { return p.ring.Tail(n) }
func (p *ManagedPort) ReadOnly() bool    { return p.cfg.ReadOnly }

func (p *ManagedPort) AcquireConsole(parent context.Context, takeover bool) (*ConsoleLease, error) {
	if p.ReadOnly() {
		return nil, errors.New("serial port is configured read-only")
	}
	ctx, cancel := context.WithCancelCause(parent)

	p.mu.Lock()
	if p.consoleLeaseID != 0 && !takeover {
		p.mu.Unlock()
		cancel(ErrConsoleBusy)
		return nil, ErrConsoleBusy
	}
	previousCancel := p.consoleCancel
	p.consoleSeq++
	leaseID := p.consoleSeq
	p.consoleLeaseID = leaseID
	p.consoleCancel = cancel
	p.mu.Unlock()

	if previousCancel != nil {
		previousCancel(ErrConsoleTakenOver)
	}
	return &ConsoleLease{port: p, id: leaseID, ctx: ctx, cancel: cancel}, nil
}

func (p *ManagedPort) ConsoleActive() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.consoleLeaseID != 0
}

func (l *ConsoleLease) active() bool {
	if l == nil || l.port == nil || l.Context().Err() != nil {
		return false
	}
	l.port.mu.RLock()
	defer l.port.mu.RUnlock()
	return l.port.consoleLeaseID == l.id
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
