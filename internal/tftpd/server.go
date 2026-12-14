// Package tftpd implements a small RFC 1350 TFTP server with the RFC 2347
// option extension, used to serve boot images to a device bootloader and to
// receive flash dumps written back by the device.
//
// Supported options: blksize (RFC 2348), timeout and tsize (RFC 2349).
// Options the server does not implement are silently left out of the OACK,
// which RFC 2347 defines as "not accepted", so the client keeps its default.
package tftpd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"sync"
	"time"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
)

const maxRecentTransfers = 20

// TransferStatus is an immutable snapshot of one TFTP transfer.
type TransferStatus struct {
	ID        uint64
	Operation string // "read" when the server sends, "write" when it receives
	Client    string
	File      string
	Path      string
	Mode      string
	BlockSize int
	Bytes     int64
	Total     int64
	Started   time.Time
	Finished  time.Time
	Done      bool
	Error     string
}

// Duration returns how long the transfer ran, or has been running.
func (t TransferStatus) Duration() time.Duration {
	if t.Done {
		return t.Finished.Sub(t.Started)
	}
	return time.Since(t.Started)
}

// Stats counts transfers handled since the server started.
type Stats struct {
	Reads         uint64
	Writes        uint64
	Errors        uint64
	BytesSent     uint64
	BytesReceived uint64
}

type Server struct {
	cfg   config.TFTPConfig
	root  string
	files *store

	conn *net.UDPConn
	wg   sync.WaitGroup

	mu     sync.Mutex
	seq    uint64
	active map[uint64]*TransferStatus
	recent []TransferStatus
	stats  Stats
}

// New validates the configuration and prepares the root directory. The socket
// is not bound until Listen or ListenAndServe is called.
func New(cfg config.TFTPConfig) (*Server, error) {
	if cfg.Listen == "" {
		cfg.Listen = "0.0.0.0:69"
	}
	if cfg.Root == "" {
		return nil, errors.New("tftp.root is empty")
	}
	if cfg.BlockSize <= 0 {
		cfg.BlockSize = 1428
	}
	if cfg.BlockSize < minBlockSize {
		cfg.BlockSize = minBlockSize
	}
	if cfg.BlockSize > maxBlockSize {
		cfg.BlockSize = maxBlockSize
	}
	if cfg.Timeout.Duration <= 0 {
		cfg.Timeout.Duration = 2 * time.Second
	}
	if cfg.Retries <= 0 {
		cfg.Retries = 5
	}

	switch cfg.Engine {
	case "", config.TFTPEngineBuiltin, config.TFTPEnginePin:
	default:
		return nil, fmt.Errorf("unknown tftp engine %q, use %q or %q", cfg.Engine, config.TFTPEngineBuiltin, config.TFTPEnginePin)
	}

	files, err := newStore(cfg)
	if err != nil {
		return nil, err
	}

	return &Server{
		cfg:    cfg,
		root:   files.Root(),
		files:  files,
		active: make(map[uint64]*TransferStatus),
	}, nil
}

// Root reports the absolute directory served by the daemon.
func (s *Server) Root() string { return s.root }

// UploadDir reports where incoming write requests are stored.
func (s *Server) UploadDir() string { return s.files.UploadDir() }

// SearchDirs reports every directory probed when a client requests a file.
func (s *Server) SearchDirs() []string { return s.files.SearchDirs() }

// Recursive reports whether a requested file is searched in subdirectories.
func (s *Server) Recursive() bool { return s.files.Recursive() }

// MaxLookupDepth reports how deep a recursive lookup descends.
func (s *Server) MaxLookupDepth() int { return s.files.MaxDepth() }

// Engine reports which protocol implementation serves transfers.
func (s *Server) Engine() string {
	if s.cfg.Engine == "" {
		return config.TFTPEngineBuiltin
	}
	return s.cfg.Engine
}

// Find resolves a filename exactly as a read request would, which makes it
// possible to check a lookup before a device tries to boot from it.
func (s *Server) Find(name string) (string, error) { return s.files.ResolveRead(name) }

// SetTempOverride stores r in a temporary file and serves it under name without
// modifying tftp.root or search_dirs.
func (s *Server) SetTempOverride(name string, r io.Reader, maxBytes int64) (string, int64, error) {
	return s.files.SetTempOverride(name, r, maxBytes)
}

// ClearOverride removes a previously registered temporary override for name.
func (s *Server) ClearOverride(name string) { s.files.ClearOverride(name) }

// ClearAllOverrides removes all temporary overrides and deletes their files.
func (s *Server) ClearAllOverrides() { s.files.ClearAllOverrides() }

// Writable reports whether write requests are accepted.
func (s *Server) Writable() bool { return s.cfg.Writable }

// Addr reports the bound UDP address, or the configured one before Listen.
func (s *Server) Addr() string {
	if s.conn != nil {
		return s.conn.LocalAddr().String()
	}
	return s.cfg.Listen
}

// Listen binds the request socket. It is separate from Serve so a caller can
// report the effective port before transfers start.
func (s *Server) Listen() error {
	if s.conn != nil {
		return errors.New("tftp server is already listening")
	}
	addr, err := net.ResolveUDPAddr("udp", s.cfg.Listen)
	if err != nil {
		return fmt.Errorf("resolve tftp listen address: %w", err)
	}
	conn, err := net.ListenUDP("udp", addr)
	if err != nil {
		return fmt.Errorf("listen tftp: %w", err)
	}
	s.conn = conn
	return nil
}

// ListenAndServe binds the socket and serves requests until ctx is cancelled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	if s.conn == nil {
		if err := s.Listen(); err != nil {
			return err
		}
	}
	return s.Serve(ctx)
}

// Serve handles requests on the socket bound by Listen. Every request is
// answered from a new socket, so each transfer owns its own transfer ID as
// required by RFC 1350.
func (s *Server) Serve(ctx context.Context) error {
	if s.conn == nil {
		return errors.New("tftp server is not listening")
	}
	defer s.conn.Close()
	defer s.files.ClearAllOverrides()

	mode := "read-only"
	if s.cfg.Writable {
		mode = "read-write"
	}
	log.Printf("tftp server listening on %s engine=%s root=%q upload_dir=%q mode=%s recursive=%v blksize<=%d",
		s.conn.LocalAddr(), s.Engine(), s.root, s.files.UploadDir(), mode, s.files.Recursive(), s.cfg.BlockSize)

	if s.Engine() == config.TFTPEnginePin {
		return s.servePin(ctx)
	}

	go func() {
		<-ctx.Done()
		_ = s.conn.Close()
	}()

	buf := make([]byte, maxRequestSize)
	for {
		n, remote, err := s.conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				s.wg.Wait()
				return nil
			}
			log.Printf("tftp read request: %v", err)
			continue
		}
		packet := append([]byte(nil), buf[:n]...)
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.handle(ctx, remote, packet)
		}()
	}
}

func (s *Server) handle(ctx context.Context, remote *net.UDPAddr, packet []byte) {
	req, err := parseRequest(packet)
	if err != nil {
		log.Printf("tftp client=%s invalid request: %v", remote, err)
		s.rejectRequest(remote, errIllegalOperation, err.Error())
		return
	}
	switch req.Mode {
	case modeOctet, modeNetascii:
	default:
		log.Printf("tftp client=%s unsupported mode %q", remote, req.Mode)
		s.rejectRequest(remote, errIllegalOperation, "unsupported transfer mode "+req.Mode)
		return
	}

	conn, err := net.DialUDP("udp", nil, remote)
	if err != nil {
		log.Printf("tftp client=%s open transfer socket: %v", remote, err)
		return
	}
	defer conn.Close()

	t := &transfer{
		srv:     s,
		conn:    conn,
		remote:  remote,
		timeout: s.cfg.Timeout.Duration,
		retries: s.cfg.Retries,
	}
	closed := make(chan struct{})
	defer close(closed)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-closed:
		}
	}()

	switch req.Op {
	case opRRQ:
		s.handleRead(ctx, t, req)
	case opWRQ:
		s.handleWrite(ctx, t, req)
	}
}

// rejectRequest answers a malformed request from a throwaway socket.
func (s *Server) rejectRequest(remote *net.UDPAddr, code uint16, message string) {
	conn, err := net.DialUDP("udp", nil, remote)
	if err != nil {
		return
	}
	defer conn.Close()
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	_, _ = conn.Write(encodeError(code, message))
	s.mu.Lock()
	s.stats.Errors++
	s.mu.Unlock()
}

// transfer carries the per-session socket and retransmission policy.
type transfer struct {
	srv     *Server
	conn    *net.UDPConn
	remote  *net.UDPAddr
	timeout time.Duration
	retries int
	rx      []byte
	id      uint64
}

func (t *transfer) sendError(code uint16, message string) {
	_ = t.conn.SetWriteDeadline(time.Now().Add(time.Second))
	_, _ = t.conn.Write(encodeError(code, message))
}

// fail reports an error to the client and marks the transfer as finished.
func (t *transfer) fail(op string, req *request, code uint16, err error) {
	t.sendError(code, err.Error())
	t.srv.finishTransfer(t.id, err)
	log.Printf("tftp op=%s client=%s file=%q failed error=%q", op, t.remote, req.Filename, err)
}

// abort ends a transfer that failed after it started. No ERROR packet is sent
// when the client already reported one or when the daemon is shutting down.
func (t *transfer) abort(op string, req *request, err error) {
	var peer *remoteError
	if !errors.As(err, &peer) && !errors.Is(err, context.Canceled) {
		t.sendError(errNotDefined, err.Error())
	}
	t.srv.finishTransfer(t.id, err)
	log.Printf("tftp op=%s client=%s file=%q aborted error=%q", op, t.remote, req.Filename, err)
}

var errTransferTimeout = errors.New("timed out waiting for a reply from the client")

// exchange sends packet and waits for a datagram accepted by handle. The
// packet is retransmitted once per timeout window until retries is exhausted.
// handle returns true when the awaited reply arrived; stray or duplicate
// datagrams keep the current window open.
func (t *transfer) exchange(ctx context.Context, packet []byte, handle func(pkt []byte) (bool, error)) error {
	for attempt := 0; attempt <= t.retries; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := t.conn.SetWriteDeadline(time.Now().Add(t.timeout)); err != nil {
			return err
		}
		if _, err := t.conn.Write(packet); err != nil {
			return err
		}
		deadline := time.Now().Add(t.timeout)
		for {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := t.conn.SetReadDeadline(deadline); err != nil {
				return err
			}
			n, err := t.conn.Read(t.rx)
			if err != nil {
				if isTimeout(err) {
					break
				}
				return err
			}
			if code, message, ok := parseError(t.rx[:n]); ok {
				return &remoteError{Code: code, Message: message}
			}
			done, err := handle(t.rx[:n])
			if err != nil {
				return err
			}
			if done {
				return nil
			}
		}
	}
	return errTransferTimeout
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// negotiation holds the option values agreed with the client.
type negotiation struct {
	blockSize int
	timeout   time.Duration
	tsize     int64
	hasTsize  bool
	accepted  []option
}

// negotiate evaluates the RFC 2347 option list. fileSize is the size announced
// back for a read request; it is ignored for writes.
func (s *Server) negotiate(req *request, fileSize int64, isRead bool) (negotiation, error) {
	neg := negotiation{
		blockSize: defaultBlockSize,
		timeout:   s.cfg.Timeout.Duration,
	}
	for _, opt := range req.Options {
		switch opt.Name {
		case "blksize":
			value, err := strconv.Atoi(opt.Value)
			if err != nil || value < minBlockSize {
				return neg, fmt.Errorf("invalid blksize %q", opt.Value)
			}
			if value > s.cfg.BlockSize {
				value = s.cfg.BlockSize
			}
			if value > maxBlockSize {
				value = maxBlockSize
			}
			neg.blockSize = value
			neg.accepted = append(neg.accepted, option{Name: "blksize", Value: strconv.Itoa(value)})
		case "timeout":
			value, err := strconv.Atoi(opt.Value)
			if err != nil || value < 1 || value > 255 {
				return neg, fmt.Errorf("invalid timeout %q", opt.Value)
			}
			neg.timeout = time.Duration(value) * time.Second
			neg.accepted = append(neg.accepted, option{Name: "timeout", Value: strconv.Itoa(value)})
		case "tsize":
			value, err := strconv.ParseInt(opt.Value, 10, 64)
			if err != nil || value < 0 {
				return neg, fmt.Errorf("invalid tsize %q", opt.Value)
			}
			if isRead {
				// The converted length of a netascii stream is unknown before
				// reading the file, so the option is left unacknowledged.
				if req.Mode == modeOctet {
					neg.tsize = fileSize
					neg.hasTsize = true
					neg.accepted = append(neg.accepted, option{Name: "tsize", Value: strconv.FormatInt(fileSize, 10)})
				}
				continue
			}
			neg.tsize = value
			neg.hasTsize = true
			neg.accepted = append(neg.accepted, option{Name: "tsize", Value: strconv.FormatInt(value, 10)})
		default:
			// Unknown options are not acknowledged, per RFC 2347.
		}
	}
	return neg, nil
}

func (s *Server) beginTransfer(operation, client, filename, mode, path string, blockSize int, total int64) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	id := s.seq
	s.active[id] = &TransferStatus{
		ID:        id,
		Operation: operation,
		Client:    client,
		File:      filename,
		Path:      path,
		Mode:      mode,
		BlockSize: blockSize,
		Total:     total,
		Started:   time.Now(),
	}
	switch operation {
	case "read":
		s.stats.Reads++
	case "write":
		s.stats.Writes++
	}
	return id
}

func (s *Server) updateTransfer(id uint64, bytes int64, blockSize int) {
	if id == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.active[id]; ok {
		st.Bytes = bytes
		if blockSize > 0 {
			st.BlockSize = blockSize
		}
	}
}

func (s *Server) setTransferTotal(id uint64, total int64) {
	if id == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.active[id]; ok {
		st.Total = total
	}
}

func (s *Server) finishTransfer(id uint64, err error) {
	if id == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.active[id]
	if !ok {
		return
	}
	delete(s.active, id)
	st.Done = true
	st.Finished = time.Now()
	if err != nil {
		st.Error = err.Error()
		s.stats.Errors++
	} else {
		switch st.Operation {
		case "read":
			s.stats.BytesSent += uint64(st.Bytes)
		case "write":
			s.stats.BytesReceived += uint64(st.Bytes)
		}
	}
	s.recent = append(s.recent, *st)
	if len(s.recent) > maxRecentTransfers {
		s.recent = s.recent[len(s.recent)-maxRecentTransfers:]
	}
}

// Transfers returns the transfers currently running, oldest first.
func (s *Server) Transfers() []TransferStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]TransferStatus, 0, len(s.active))
	for _, st := range s.active {
		out = append(out, *st)
	}
	sortTransfers(out)
	return out
}

// Recent returns the most recently finished transfers, oldest first.
func (s *Server) Recent() []TransferStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]TransferStatus(nil), s.recent...)
}

// Stats returns the counters accumulated since the server started.
func (s *Server) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats
}

func sortTransfers(list []TransferStatus) {
	for i := 1; i < len(list); i++ {
		for j := i; j > 0 && list[j].ID < list[j-1].ID; j-- {
			list[j], list[j-1] = list[j-1], list[j]
		}
	}
}

// ListEntry describes one file below the served root.
type ListEntry struct {
	Name     string
	Dir      string
	Size     int64
	Modified time.Time
	IsDir    bool
}

// List reads one directory in every search path. An empty subdir lists the
// top level of each of them, so uploads are visible next to the served images.
func (s *Server) List(subdir string) ([]ListEntry, error) {
	var clean string
	if subdir != "" && subdir != "." && subdir != "/" {
		var err error
		if clean, err = cleanRequestName(subdir); err != nil {
			return nil, err
		}
	}

	var out []ListEntry
	var lastErr error
	found := false
	for _, dir := range s.files.SearchDirs() {
		target := dir
		if clean != "" {
			resolved, err := resolveWithin(dir, clean)
			if err != nil {
				lastErr = err
				continue
			}
			target = resolved
		}
		entries, err := os.ReadDir(target)
		if err != nil {
			lastErr = err
			continue
		}
		found = true
		for _, entry := range entries {
			info, err := entry.Info()
			if err != nil {
				continue
			}
			name := entry.Name()
			if entry.IsDir() {
				name += "/"
			}
			out = append(out, ListEntry{
				Name:     name,
				Dir:      dir,
				Size:     info.Size(),
				Modified: info.ModTime(),
				IsDir:    entry.IsDir(),
			})
		}
	}
	if !found && lastErr != nil {
		return nil, lastErr
	}
	return out, nil
}

// RelativePath renders a served path relative to the directory holding it.
func (s *Server) RelativePath(path string) string { return s.files.Display(path) }
