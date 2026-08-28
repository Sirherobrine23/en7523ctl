package sshserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/progressbar"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/seriald"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/tftpd"
)

type Server struct {
	cfg  config.DaemonConfig
	hub  *seriald.Hub
	ssh  *ssh.ServerConfig
	tftp *tftpd.Server
}

func New(cfg config.DaemonConfig, hub *seriald.Hub) (*Server, error) {
	keyData, err := os.ReadFile(cfg.HostKey)
	if err != nil {
		return nil, fmt.Errorf("read host key: %w", err)
	}
	signer, err := ssh.ParsePrivateKey(keyData)
	if err != nil {
		return nil, fmt.Errorf("parse host key: %w", err)
	}
	authorized, err := loadAuthorizedKeys(cfg.AuthorizedKeys)
	if err != nil {
		return nil, err
	}
	serverCfg := &ssh.ServerConfig{
		NoClientAuth: false,
		PublicKeyCallback: func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if cfg.User != "" && meta.User() != cfg.User {
				return nil, fmt.Errorf("user %q is not allowed", meta.User())
			}
			if _, ok := authorized[string(key.Marshal())]; !ok {
				return nil, errors.New("public key is not authorized")
			}
			return &ssh.Permissions{}, nil
		},
	}
	serverCfg.AddHostKey(signer)
	return &Server{cfg: cfg, hub: hub, ssh: serverCfg}, nil
}

func loadAuthorizedKeys(path string) (map[string]struct{}, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read authorized keys: %w", err)
	}
	keys := make(map[string]struct{})
	for len(data) > 0 {
		key, _, _, rest, err := ssh.ParseAuthorizedKey(data)
		if err != nil {
			return nil, fmt.Errorf("parse authorized keys: %w", err)
		}
		keys[string(key.Marshal())] = struct{}{}
		data = bytes.TrimSpace(rest)
	}
	if len(keys) == 0 {
		return nil, errors.New("authorized_keys contains no keys")
	}
	return keys, nil
}

func (s *Server) Serve(ctx context.Context) error {
	listener, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	go func() { <-ctx.Done(); _ = listener.Close() }()
	log.Printf("SSH serial log server listening on %s", s.cfg.Listen)
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			log.Printf("accept SSH: %v", err)
			continue
		}
		go s.handleConn(ctx, conn)
	}
}

func (s *Server) handleConn(ctx context.Context, raw net.Conn) {
	defer raw.Close()
	conn, chans, reqs, err := ssh.NewServerConn(raw, s.ssh)
	if err != nil {
		log.Printf("SSH handshake from %s failed: %v", raw.RemoteAddr(), err)
		return
	}
	defer conn.Close()
	log.Printf("SSH login user=%s remote=%s", conn.User(), conn.RemoteAddr())
	go ssh.DiscardRequests(reqs)
	for ch := range chans {
		if ch.ChannelType() != "session" {
			_ = ch.Reject(ssh.UnknownChannelType, "only session channels are supported")
			continue
		}
		channel, requests, err := ch.Accept()
		if err != nil {
			continue
		}
		go s.handleSession(ctx, conn, channel, requests)
	}
}

func (s *Server) handleSession(parent context.Context, conn *ssh.ServerConn, ch ssh.Channel, requests <-chan *ssh.Request) {
	defer log.Printf("SSH session for %s closed", conn.RemoteAddr())
	defer ch.Close()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	hasPTY := false
	for req := range requests {
		switch req.Type {
		case "pty-req":
			hasPTY = true
			req.Reply(true, nil)
		case "env":
			req.Reply(false, nil)
		case "shell":
			req.Reply(true, nil)
			status := s.shell(ctx, ch, hasPTY)
			sendExitStatus(ch, status)
			return
		case "exec":
			var payload struct{ Command string }
			if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
				req.Reply(false, nil)
				return
			}
			req.Reply(true, nil)
			args, parseErr := splitCommandLine(payload.Command)
			if parseErr != nil {
				fmt.Fprintf(ch, "invalid command line: %v\r\n", parseErr)
				sendExitStatus(ch, 2)
				return
			}
			status := s.execute(ctx, ch, ch, args)
			sendExitStatus(ch, status)
			return
		default:
			req.Reply(false, nil)
		}
	}
}

func (s *Server) shell(ctx context.Context, ch ssh.Channel, hasPTY bool) int {
	if hasPTY {
		s.printTUIHeader(ch)
	} else {
		io.WriteString(ch, "en7523ctl serial console\r\nType 'help' for commands.\r\n")
	}
	r := bufio.NewReader(ch)
	terminal := newLineReader(r, ch, hasPTY)
	if hasPTY {
		terminal.SetCompleter(s.completeShellLine)
	}
	for {
		line, err := terminal.ReadLinePrompt("en7523> ")
		if err != nil {
			if errors.Is(err, errLineInterrupted) {
				continue
			}
			if errors.Is(err, io.EOF) {
				return 0
			}
			fmt.Fprintf(ch, "\r\nshell input error: %v\r\n", err)
			return 1
		}
		args, parseErr := splitCommandLine(strings.TrimSpace(line))
		if parseErr != nil {
			fmt.Fprintf(ch, "parse error: %v\r\n", parseErr)
			continue
		}
		if len(args) == 0 {
			continue
		}
		if args[0] == "exit" || args[0] == "quit" {
			return 0
		}
		if status := s.execute(ctx, ch, r, args); status != 0 {
			fmt.Fprintf(ch, "command failed with status %d\r\n", status)
		}
	}
}

func (s *Server) printTUIHeader(ch ssh.Channel) {
	io.WriteString(ch, "\r\n")
	io.WriteString(ch, "en7523ctl serial console\r\n")
	io.WriteString(ch, "Tab/Shift-Tab: complete and cycle  Up/Down: history  Ctrl-C: cancel  Ctrl-D: exit\r\n")
	io.WriteString(ch, "Inside a writable console: Ctrl-] opens commands; Ctrl-A Ctrl-S starts XMODEM send.\r\n")
	io.WriteString(ch, "Type 'help' for commands or 'status' for ports.\r\n\r\n")
}

func (s *Server) execute(ctx context.Context, ch ssh.Channel, input io.Reader, args []string) int {
	if len(args) == 0 {
		return 0
	}
	switch args[0] {
	case "help", "?":
		io.WriteString(ch, "Commands:\r\n  list|status                         list serial ports\r\n  tail <name> [bytes]                 show in-memory buffered log\r\n  log <name> [-f] [bytes]             read current per-boot log\r\n  global-log <name> [-f] [bytes]      read append-only raw log for one UART\r\n  unified-global-log [-f] [bytes]     read daemon-wide NDJSON UART log\r\n  attach <name>                       follow log; Ctrl-C detaches\r\n  console <name> [--takeover]         read/write console; Ctrl-] commands, Ctrl-A Ctrl-S XMODEM\r\n  tftp [status|ls [dir]|find <file>]  show TFTP state, served files, or a lookup\r\n  xmodem-send <name> <file> [1k]      send file with XMODEM and progress\r\n  xmodem-receive <name> <file>        receive file with XMODEM and progress\r\n  ymodem-send <name> <file> [name]    send file with YMODEM and progress\r\n  ymodem-receive <name> <dir>         receive file with YMODEM and progress\r\n  exit                                close shell\r\n")
		return 0
	case "list", "status":
		if path := s.hub.UnifiedGlobalLogFile(); path != "" {
			fmt.Fprintf(ch, "unified_global_log=%q\r\n", path)
		}
		for _, name := range s.hub.Names() {
			p, _ := s.hub.Port(name)
			st := p.Status()
			state := "disconnected"
			if st.Connected {
				state = "connected"
			}
			mode := "rw"
			if st.ReadOnly {
				mode = "ro"
			}
			console := "idle"
			if st.ConsoleActive {
				console = "active"
			}
			fmt.Fprintf(ch, "%-16s %-12s %-3s console=%-6s baud=%-7d device=%s bytes=%d", st.Name, state, mode, console, st.Baud, st.Device, st.BytesRead)
			if st.LogFile != "" {
				fmt.Fprintf(ch, " log=%q", st.LogFile)
			}
			if st.GlobalLogFile != "" {
				fmt.Fprintf(ch, " global_log=%q", st.GlobalLogFile)
			}
			if st.LastError != "" {
				fmt.Fprintf(ch, " error=%q", st.LastError)
			}
			io.WriteString(ch, "\r\n")
		}
		return 0
	case "tail":
		if len(args) < 2 {
			io.WriteString(ch, "usage: tail <name> [bytes]\r\n")
			return 2
		}
		p, ok := s.hub.Port(args[1])
		if !ok {
			io.WriteString(ch, "unknown serial port\r\n")
			return 1
		}
		n := 64 * 1024
		if len(args) >= 3 {
			parsed, err := strconv.Atoi(args[2])
			if err != nil || parsed < 0 {
				io.WriteString(ch, "invalid byte count\r\n")
				return 2
			}
			n = parsed
		}
		_, _ = ch.Write(p.Tail(n))
		return 0
	case "log":
		if len(args) < 2 {
			io.WriteString(ch, "usage: log <name> [-f|--follow] [tail-bytes]\r\n")
			return 2
		}
		followLogs, tailArg, ok := parseFollowTailArgs(args[2:])
		if !ok {
			io.WriteString(ch, "usage: log <name> [-f|--follow] [tail-bytes]\r\n")
			return 2
		}
		p, ok := s.hub.Port(args[1])
		if !ok {
			io.WriteString(ch, "unknown serial port\r\n")
			return 1
		}
		var tailBytes int64
		if tailArg != "" {
			parsed, err := strconv.ParseInt(tailArg, 10, 64)
			if err != nil || parsed < 0 {
				io.WriteString(ch, "invalid byte count\r\n")
				return 2
			}
			tailBytes = parsed
		}
		if followLogs {
			return followPortLog(ctx, ch, input, p, p.CopyLog, tailBytes)
		}
		if err := p.CopyLog(ch, tailBytes); err != nil {
			fmt.Fprintf(ch, "cannot read persistent log: %v\r\n", err)
			return 1
		}
		return 0
	case "global-log", "all-log":
		if len(args) < 2 {
			io.WriteString(ch, "usage: global-log <name> [-f|--follow] [tail-bytes]\r\n")
			return 2
		}
		followLogs, tailArg, ok := parseFollowTailArgs(args[2:])
		if !ok {
			io.WriteString(ch, "usage: global-log <name> [-f|--follow] [tail-bytes]\r\n")
			return 2
		}
		p, ok := s.hub.Port(args[1])
		if !ok {
			io.WriteString(ch, "unknown serial port\r\n")
			return 1
		}
		var tailBytes int64
		if tailArg != "" {
			parsed, err := strconv.ParseInt(tailArg, 10, 64)
			if err != nil || parsed < 0 {
				io.WriteString(ch, "invalid byte count\r\n")
				return 2
			}
			tailBytes = parsed
		}
		if followLogs {
			return followPortLog(ctx, ch, input, p, p.CopyGlobalLog, tailBytes)
		}
		if err := p.CopyGlobalLog(ch, tailBytes); err != nil {
			fmt.Fprintf(ch, "cannot read global serial log: %v\r\n", err)
			return 1
		}
		return 0
	case "unified-global-log", "daemon-global-log":
		followLogs, tailArg, ok := parseFollowTailArgs(args[1:])
		if !ok {
			io.WriteString(ch, "usage: unified-global-log [-f|--follow] [tail-bytes]\r\n")
			return 2
		}
		var tailBytes int64
		if tailArg != "" {
			parsed, err := strconv.ParseInt(tailArg, 10, 64)
			if err != nil || parsed < 0 {
				io.WriteString(ch, "invalid byte count\r\n")
				return 2
			}
			tailBytes = parsed
		}
		if followLogs {
			return followUnifiedGlobalLog(ctx, ch, input, s.hub, tailBytes)
		}
		if err := s.hub.CopyUnifiedGlobalLogCompose(ch, tailBytes); err != nil {
			fmt.Fprintf(ch, "cannot read unified serial global log: %v\r\n", err)
			return 1
		}
		return 0
	case "attach":
		if len(args) != 2 {
			io.WriteString(ch, "usage: attach <name>\r\n")
			return 2
		}
		p, ok := s.hub.Port(args[1])
		if !ok {
			io.WriteString(ch, "unknown serial port\r\n")
			return 1
		}
		return follow(ctx, ch, input, p, false)
	case "console", "monitor":
		if len(args) < 2 || len(args) > 3 {
			io.WriteString(ch, "usage: console <name> [--takeover|-t]\r\n")
			return 2
		}
		takeover := false
		if len(args) == 3 {
			switch args[2] {
			case "--takeover", "-t":
				takeover = true
			default:
				io.WriteString(ch, "usage: console <name> [--takeover|-t]\r\n")
				return 2
			}
		}
		p, ok := s.hub.Port(args[1])
		if !ok {
			io.WriteString(ch, "unknown serial port\r\n")
			return 1
		}
		lease, err := p.AcquireConsole(ctx, takeover)
		if err != nil {
			if errors.Is(err, seriald.ErrConsoleBusy) {
				fmt.Fprintf(ch, "serial port already has an active writable console; use `console %s --takeover` to close it and transfer ownership\r\n", args[1])
			} else {
				fmt.Fprintf(ch, "cannot open serial console: %v\r\n", err)
			}
			return 1
		}
		defer lease.Release()
		if takeover {
			io.WriteString(ch, "previous writable console closed; ownership transferred to this session\r\n")
		}
		return followConsole(ch, input, p, lease)
	case "tftp":
		return s.executeTFTP(ch, args)
	case "xmodem-send":
		if len(args) < 3 || len(args) > 4 {
			io.WriteString(ch, "usage: xmodem-send <name> <file> [1k]\r\n")
			return 2
		}
		p, ok := s.hub.Port(args[1])
		if !ok {
			io.WriteString(ch, "unknown serial port\r\n")
			return 1
		}
		data, err := os.ReadFile(args[2])
		if err != nil {
			fmt.Fprintf(ch, "cannot read file: %v\r\n", err)
			return 1
		}
		oneK := len(args) == 4 && strings.EqualFold(args[3], "1k")
		if len(args) == 4 && !oneK {
			io.WriteString(ch, "invalid XMODEM mode; use 1k or omit it\r\n")
			return 2
		}
		bar := progressbar.New(ch, "XMODEM send", int64(len(data)))
		if err := p.XModemSend(ctx, data, oneK, bar.Update); err != nil {
			bar.Abort("failed")
			fmt.Fprintf(ch, "xmodem send failed: %v\r\n", err)
			return 1
		}
		bar.Finish()
		fmt.Fprintf(ch, "sent %d bytes\r\n", len(data))
		return 0
	case "xmodem-receive":
		if len(args) != 3 {
			io.WriteString(ch, "usage: xmodem-receive <name> <file>\r\n")
			return 2
		}
		p, ok := s.hub.Port(args[1])
		if !ok {
			io.WriteString(ch, "unknown serial port\r\n")
			return 1
		}
		bar := progressbar.New(ch, "XMODEM receive", 0)
		data, err := p.XModemReceive(ctx, bar.Update)
		if err != nil {
			bar.Abort("failed")
			fmt.Fprintf(ch, "xmodem receive failed: %v\r\n", err)
			return 1
		}
		bar.Finish()
		if err := os.WriteFile(args[2], data, 0o644); err != nil {
			fmt.Fprintf(ch, "cannot write file: %v\r\n", err)
			return 1
		}
		fmt.Fprintf(ch, "received %d bytes into %s\r\n", len(data), args[2])
		return 0
	case "ymodem-send":
		if len(args) < 3 || len(args) > 4 {
			io.WriteString(ch, "usage: ymodem-send <name> <file> [remote-name]\r\n")
			return 2
		}
		p, ok := s.hub.Port(args[1])
		if !ok {
			io.WriteString(ch, "unknown serial port\r\n")
			return 1
		}
		data, err := os.ReadFile(args[2])
		if err != nil {
			fmt.Fprintf(ch, "cannot read file: %v\r\n", err)
			return 1
		}
		filename := filepath.Base(args[2])
		if len(args) == 4 {
			filename = args[3]
		}
		bar := progressbar.New(ch, "YMODEM send", int64(len(data)))
		if err := p.YModemSend(ctx, data, filename, bar.Update); err != nil {
			bar.Abort("failed")
			fmt.Fprintf(ch, "ymodem send failed: %v\r\n", err)
			return 1
		}
		bar.Finish()
		fmt.Fprintf(ch, "sent %d bytes as %s\r\n", len(data), filename)
		return 0
	case "ymodem-receive":
		if len(args) != 3 {
			io.WriteString(ch, "usage: ymodem-receive <name> <dir>\r\n")
			return 2
		}
		p, ok := s.hub.Port(args[1])
		if !ok {
			io.WriteString(ch, "unknown serial port\r\n")
			return 1
		}
		bar := progressbar.New(ch, "YMODEM receive", 0)
		filename, data, err := p.YModemReceive(ctx, bar.Update)
		if err != nil {
			bar.Abort("failed")
			fmt.Fprintf(ch, "ymodem receive failed: %v\r\n", err)
			return 1
		}
		bar.Finish()
		if filename == "" {
			filename = "ymodem.bin"
		}
		path := filepath.Join(args[2], filepath.Base(filename))
		if err := os.WriteFile(path, data, 0o644); err != nil {
			fmt.Fprintf(ch, "cannot write file: %v\r\n", err)
			return 1
		}
		fmt.Fprintf(ch, "received %d bytes into %s\r\n", len(data), path)
		return 0
	default:
		fmt.Fprintf(ch, "unknown command %q\r\n", args[0])
		return 127
	}
}

func follow(parent context.Context, ch ssh.Channel, input io.Reader, p *seriald.ManagedPort, writable bool) int {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if snapshot := p.Snapshot(); len(snapshot) > 0 {
		_, _ = ch.Write(snapshot)
	}
	updates, unsubscribe := p.Subscribe()
	defer unsubscribe()
	inputErr := make(chan error, 1)
	go func() {
		buf := make([]byte, 1024)
		for {
			n, err := input.Read(buf)
			if n > 0 {
				data := buf[:n]
				detach := byte(3)
				if writable {
					detach = 0x1d
				}
				if bytes.IndexByte(data, detach) >= 0 {
					inputErr <- nil
					return
				}
				if writable {
					if _, werr := p.Write(data); werr != nil {
						inputErr <- werr
						return
					}
				}
			}
			if err != nil {
				inputErr <- err
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return 0
		case err := <-inputErr:
			if err != nil && !errors.Is(err, io.EOF) {
				fmt.Fprintf(ch, "\r\nconsole error: %v\r\n", err)
				return 1
			}
			return 0
		case data, ok := <-updates:
			if !ok {
				return 0
			}
			if _, err := ch.Write(data); err != nil {
				return 1
			}
		}
	}
}

const maxConsoleCommandBuffer = 1 << 20

var errConsoleTransferCanceled = errors.New("console transfer canceled by user")

type consoleInputEvent struct {
	value byte
	err   error
}

type consoleInputPump struct {
	requests chan struct{}
	events   chan consoleInputEvent
	stop     chan struct{}

	mu      sync.Mutex
	reading bool
}

func newConsoleInputPump(input io.Reader) *consoleInputPump {
	pump := &consoleInputPump{
		requests: make(chan struct{}, 1),
		events:   make(chan consoleInputEvent),
		stop:     make(chan struct{}),
	}
	go func() {
		byteReader, hasByteReader := input.(io.ByteReader)
		for {
			select {
			case <-pump.stop:
				return
			case <-pump.requests:
			}

			var value byte
			var err error
			if hasByteReader {
				value, err = byteReader.ReadByte()
			} else {
				var one [1]byte
				_, err = io.ReadFull(input, one[:])
				value = one[0]
			}
			pump.mu.Lock()
			pump.reading = false
			pump.mu.Unlock()
			select {
			case pump.events <- consoleInputEvent{value: value, err: err}:
			case <-pump.stop:
				return
			}
		}
	}()
	return pump
}

func (p *consoleInputPump) request() {
	p.mu.Lock()
	if p.reading {
		p.mu.Unlock()
		return
	}
	p.reading = true
	p.mu.Unlock()
	select {
	case p.requests <- struct{}{}:
	case <-p.stop:
		p.mu.Lock()
		p.reading = false
		p.mu.Unlock()
	}
}

func (p *consoleInputPump) close() {
	select {
	case <-p.stop:
	default:
		close(p.stop)
	}
}

type consoleCommandKind int

const (
	consoleCommandInvalid consoleCommandKind = iota
	consoleCommandHelp
	consoleCommandResume
	consoleCommandClose
	consoleCommandXModemSend
	consoleCommandYModemSend
)

type consoleCommand struct {
	kind       consoleCommandKind
	path       string
	remoteName string
	oneK       bool
}

func parseConsoleCommand(line string) (consoleCommand, error) {
	args, err := splitCommandLine(strings.TrimSpace(line))
	if err != nil {
		return consoleCommand{}, err
	}
	if len(args) == 0 {
		return consoleCommand{kind: consoleCommandResume}, nil
	}
	switch strings.ToLower(args[0]) {
	case "help", "?":
		return consoleCommand{kind: consoleCommandHelp}, nil
	case "resume", "continue", "r":
		return consoleCommand{kind: consoleCommandResume}, nil
	case "close", "detach", "exit", "quit", ".":
		return consoleCommand{kind: consoleCommandClose}, nil
	case "xmodem-send", "xsend", "x":
		if len(args) < 2 || len(args) > 3 {
			return consoleCommand{}, errors.New("usage: xmodem-send <file> [1k]")
		}
		oneK := false
		if len(args) == 3 {
			if !strings.EqualFold(args[2], "1k") {
				return consoleCommand{}, errors.New("XMODEM mode must be 1k")
			}
			oneK = true
		}
		return consoleCommand{kind: consoleCommandXModemSend, path: args[1], oneK: oneK}, nil
	case "ymodem-send", "ysend", "y":
		if len(args) < 2 || len(args) > 3 {
			return consoleCommand{}, errors.New("usage: ymodem-send <file> [remote-name]")
		}
		remoteName := filepath.Base(args[1])
		if len(args) == 3 {
			remoteName = args[2]
		}
		return consoleCommand{kind: consoleCommandYModemSend, path: args[1], remoteName: remoteName}, nil
	default:
		return consoleCommand{}, fmt.Errorf("unknown console command %q", args[0])
	}
}

func writeConsoleCommandHelp(ch io.Writer) {
	io.WriteString(ch, "Console commands:\r\n")
	io.WriteString(ch, "  resume | r                         return to the serial console\r\n")
	io.WriteString(ch, "  close | .                          close this writable console\r\n")
	io.WriteString(ch, "  xmodem-send <file> [1k]            send a host file with XMODEM\r\n")
	io.WriteString(ch, "  ymodem-send <file> [remote-name]   send a host file with YMODEM\r\n")
	io.WriteString(ch, "  Tab / Shift-Tab                    complete and cycle commands or host files\r\n")
	io.WriteString(ch, "  Ctrl-A Ctrl-S                      open the XMODEM send prompt from UART mode\r\n")
	io.WriteString(ch, "  Ctrl-A Ctrl-A                      send a literal Ctrl-A byte to the UART\r\n")
	io.WriteString(ch, "  Ctrl-C                             cancel a transfer or resume\r\n")
}

func flushConsoleBufferedOutput(ch io.Writer, buffered *bytes.Buffer, dropped *bool) error {
	if *dropped {
		if _, err := io.WriteString(ch, "\r\n[console] some UART output was omitted while command mode was active\r\n"); err != nil {
			return err
		}
		*dropped = false
	}
	if buffered.Len() == 0 {
		return nil
	}
	_, err := ch.Write(buffered.Bytes())
	buffered.Reset()
	return err
}

func redrawConsoleCommandLine(ch io.Writer, line []byte) {
	_, _ = io.WriteString(ch, "\r\x1b[2Kconsole> ")
	_, _ = ch.Write(line)
}

func showConsoleCompletions(ch io.Writer, line []byte, candidates []string) {
	if len(candidates) <= 1 {
		return
	}
	_, _ = io.WriteString(ch, "\r\n")
	_, _ = io.WriteString(ch, formatCompletionCandidates(candidates))
	redrawConsoleCommandLine(ch, line)
}

func resolveCtrlAEscape(next byte) (forward []byte, xmodemSend bool) {
	switch next {
	case 0x13: // Ctrl-S
		return nil, true
	case 0x01: // Ctrl-A Ctrl-A sends one literal Ctrl-A.
		return []byte{0x01}, false
	default:
		return []byte{0x01, next}, false
	}
}

func followConsole(ch ssh.Channel, input io.Reader, p *seriald.ManagedPort, lease *seriald.ConsoleLease) int {
	if snapshot := p.Snapshot(); len(snapshot) > 0 {
		_, _ = ch.Write(snapshot)
	}
	updates, unsubscribe := p.Subscribe()
	defer func() { unsubscribe() }()

	pump := newConsoleInputPump(input)
	defer pump.close()
	pump.request()

	var commandLine []byte
	var commandCompletion tabCompletion
	var commandEscapeBuf []byte
	var buffered bytes.Buffer
	commandMode := false
	commandEscapeState := 0
	ctrlAPending := false
	droppedOutput := false
	skipCommandLF := false

	enterCommandMode := func(initial, message string) {
		commandMode = true
		ctrlAPending = false
		commandLine = append(commandLine[:0], initial...)
		commandCompletion.reset()
		commandEscapeState = 0
		commandEscapeBuf = commandEscapeBuf[:0]
		if message != "" {
			fmt.Fprintf(ch, "\r\n[console] %s\r\n", message)
		} else {
			io.WriteString(ch, "\r\n[console] command mode; type `help` for commands\r\n")
		}
		redrawConsoleCommandLine(ch, commandLine)
	}

	completeCommandLine := func(reverse bool) {
		newLine, candidates, changed := commandCompletion.complete(string(commandLine), completeConsoleLine, reverse)
		commandLine = append(commandLine[:0], newLine...)
		if changed {
			redrawConsoleCommandLine(ch, commandLine)
		}
		showConsoleCompletions(ch, commandLine, candidates)
	}

	for {
		select {
		case <-lease.Context().Done():
			if errors.Is(context.Cause(lease.Context()), seriald.ErrConsoleTakenOver) {
				_, _ = io.WriteString(ch, "\r\n[console] connection closed: ownership transferred to another session\r\n")
				_ = ch.Close()
			}
			return 0
		case event := <-pump.events:
			if event.err != nil {
				if !errors.Is(event.err, io.EOF) {
					fmt.Fprintf(ch, "\r\nconsole input error: %v\r\n", event.err)
					return 1
				}
				return 0
			}
			b := event.value
			if skipCommandLF {
				skipCommandLF = false
				if b == '\n' {
					pump.request()
					continue
				}
			}

			if !commandMode {
				if ctrlAPending {
					ctrlAPending = false
					forward, xmodemSend := resolveCtrlAEscape(b)
					if xmodemSend {
						enterCommandMode("xmodem-send ", "XMODEM send: select a host file; append `1k` to use XMODEM-1K")
					} else if len(forward) > 0 {
						if _, err := p.Write(forward); err != nil {
							fmt.Fprintf(ch, "\r\nconsole error: %v\r\n", err)
							return 1
						}
					}
					pump.request()
					continue
				}

				switch b {
				case 0x01: // Ctrl-A starts the picocom-compatible local escape sequence.
					ctrlAPending = true
				case 0x1d: // Ctrl-]
					enterCommandMode("", "")
				default:
					if _, err := p.Write([]byte{b}); err != nil {
						fmt.Fprintf(ch, "\r\nconsole error: %v\r\n", err)
						return 1
					}
				}
				pump.request()
				continue
			}

			if commandEscapeState != 0 {
				commandEscapeBuf = append(commandEscapeBuf, b)
				switch commandEscapeState {
				case 1:
					if b == '[' || b == 'O' {
						commandEscapeState = 2
					} else {
						commandEscapeState = 0
						commandEscapeBuf = commandEscapeBuf[:0]
						commandCompletion.reset()
					}
				case 2:
					if b >= 0x40 && b <= 0x7e {
						if b == 'Z' { // Shift-Tab
							completeCommandLine(true)
						} else {
							commandCompletion.reset()
						}
						commandEscapeState = 0
						commandEscapeBuf = commandEscapeBuf[:0]
					}
				}
				pump.request()
				continue
			}
			if b == 0x1b {
				commandEscapeState = 1
				commandEscapeBuf = commandEscapeBuf[:0]
				pump.request()
				continue
			}

			switch b {
			case 0x03, 0x1d: // Ctrl-C or Ctrl-] resumes from command mode.
				commandCompletion.reset()
				io.WriteString(ch, "^C\r\n[console] resumed\r\n")
				commandMode = false
				commandLine = commandLine[:0]
				if err := flushConsoleBufferedOutput(ch, &buffered, &droppedOutput); err != nil {
					return 1
				}
			case 0x04: // Ctrl-D closes from command mode.
				commandCompletion.reset()
				io.WriteString(ch, "\r\n[console] closed\r\n")
				return 0
			case '\t':
				completeCommandLine(false)
			case '\r', '\n':
				commandCompletion.reset()
				if b == '\r' {
					skipCommandLF = true
				}
				io.WriteString(ch, "\r\n")
				command, err := parseConsoleCommand(string(commandLine))
				commandLine = commandLine[:0]
				if err != nil {
					fmt.Fprintf(ch, "%v\r\nconsole> ", err)
					break
				}
				switch command.kind {
				case consoleCommandHelp:
					writeConsoleCommandHelp(ch)
					io.WriteString(ch, "console> ")
				case consoleCommandResume:
					io.WriteString(ch, "[console] resumed\r\n")
					commandMode = false
					if err := flushConsoleBufferedOutput(ch, &buffered, &droppedOutput); err != nil {
						return 1
					}
				case consoleCommandClose:
					io.WriteString(ch, "[console] closed\r\n")
					return 0
				case consoleCommandXModemSend, consoleCommandYModemSend:
					data, readErr := os.ReadFile(command.path)
					if readErr != nil {
						fmt.Fprintf(ch, "cannot read file: %v\r\nconsole> ", readErr)
						break
					}
					if err := flushConsoleBufferedOutput(ch, &buffered, &droppedOutput); err != nil {
						return 1
					}
					unsubscribe()
					transferErr := runConsoleSend(ch, pump, lease, command, data)
					updates, unsubscribe = p.Subscribe()
					if errors.Is(context.Cause(lease.Context()), seriald.ErrConsoleTakenOver) {
						continue
					}
					if transferErr != nil && !errors.Is(transferErr, errConsoleTransferCanceled) {
						fmt.Fprintf(ch, "[console] transfer failed: %v\r\n", transferErr)
					}
					io.WriteString(ch, "[console] resumed\r\n")
					commandMode = false
				}
			case 0x08, 0x7f:
				commandCompletion.reset()
				if removeLastRune(&commandLine) {
					io.WriteString(ch, "\b \b")
				}
			case 0x15: // Ctrl-U
				commandCompletion.reset()
				for removeLastRune(&commandLine) {
					io.WriteString(ch, "\b \b")
				}
			default:
				commandCompletion.reset()
				if b >= 0x20 {
					commandLine = append(commandLine, b)
					_, _ = ch.Write([]byte{b})
				}
			}
			pump.request()
		case data, ok := <-updates:
			if !ok {
				return 0
			}
			if commandMode {
				if buffered.Len()+len(data) <= maxConsoleCommandBuffer {
					buffered.Write(data)
				} else {
					droppedOutput = true
				}
				continue
			}
			if _, err := ch.Write(data); err != nil {
				return 1
			}
		}
	}
}

func runConsoleSend(ch ssh.Channel, pump *consoleInputPump, lease *seriald.ConsoleLease, command consoleCommand, data []byte) error {
	transferCtx, cancel := context.WithCancelCause(lease.Context())
	defer cancel(context.Canceled)

	label := "XMODEM send"
	if command.kind == consoleCommandYModemSend {
		label = "YMODEM send"
	}
	bar := progressbar.New(ch, label, int64(len(data)))
	done := make(chan error, 1)
	go func() {
		var err error
		if command.kind == consoleCommandXModemSend {
			err = lease.XModemSend(transferCtx, data, command.oneK, bar.Update)
		} else {
			err = lease.YModemSend(transferCtx, data, command.remoteName, bar.Update)
		}
		done <- err
	}()

	pump.request()
	for {
		select {
		case err := <-done:
			if err != nil {
				if errors.Is(context.Cause(transferCtx), errConsoleTransferCanceled) {
					bar.Abort("canceled")
					return errConsoleTransferCanceled
				}
				bar.Abort("failed")
				return err
			}
			bar.Finish()
			if command.kind == consoleCommandYModemSend {
				fmt.Fprintf(ch, "sent %d bytes as %s\r\n", len(data), command.remoteName)
			} else {
				fmt.Fprintf(ch, "sent %d bytes\r\n", len(data))
			}
			return nil
		case event := <-pump.events:
			if event.err != nil {
				cancel(event.err)
				continue
			}
			if event.value == 0x03 {
				cancel(errConsoleTransferCanceled)
			}
			pump.request()
		case <-lease.Context().Done():
			cancel(context.Cause(lease.Context()))
		}
	}
}

func parseFollowTailArgs(args []string) (bool, string, bool) {
	var follow bool
	var tail string
	for _, arg := range args {
		switch arg {
		case "-f", "--follow":
			if follow {
				return false, "", false
			}
			follow = true
		default:
			if tail != "" {
				return false, "", false
			}
			tail = arg
		}
	}
	return follow, tail, true
}

func followPortLog(parent context.Context, ch ssh.Channel, input io.Reader, p *seriald.ManagedPort, copyInitial func(io.Writer, int64) error, tailBytes int64) int {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	updates, unsubscribe := p.Subscribe()
	defer unsubscribe()
	if err := copyInitial(ch, tailBytes); err != nil {
		fmt.Fprintf(ch, "waiting for new serial log data: %v\r\n", err)
	}
	inputErr := watchDetach(input, byte(3))
	for {
		select {
		case <-ctx.Done():
			return 0
		case err := <-inputErr:
			if err != nil && !errors.Is(err, io.EOF) {
				fmt.Fprintf(ch, "\r\nfollow error: %v\r\n", err)
				return 1
			}
			return 0
		case data, ok := <-updates:
			if !ok {
				return 0
			}
			if _, err := ch.Write(data); err != nil {
				return 1
			}
		}
	}
}

func followUnifiedGlobalLog(parent context.Context, ch ssh.Channel, input io.Reader, hub *seriald.Hub, tailBytes int64) int {
	updates, unsubscribe, err := hub.SubscribeUnifiedGlobalLog()
	if err != nil {
		fmt.Fprintf(ch, "cannot follow unified serial global log: %v\r\n", err)
		return 1
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer unsubscribe()
	if err := hub.CopyUnifiedGlobalLogCompose(ch, tailBytes); err != nil {
		fmt.Fprintf(ch, "waiting for new unified serial global log data: %v\r\n", err)
	}
	inputErr := watchDetach(input, byte(3))
	for {
		select {
		case <-ctx.Done():
			return 0
		case err := <-inputErr:
			if err != nil && !errors.Is(err, io.EOF) {
				fmt.Fprintf(ch, "\r\nfollow error: %v\r\n", err)
				return 1
			}
			return 0
		case data, ok := <-updates:
			if !ok {
				return 0
			}
			rendered, err := seriald.RenderUnifiedGlobalLogCompose(data)
			if err != nil {
				fmt.Fprintf(ch, "\r\nfollow error: %v\r\n", err)
				return 1
			}
			if _, err := ch.Write(rendered); err != nil {
				return 1
			}
		}
	}
}

func watchDetach(input io.Reader, detach byte) <-chan error {
	inputErr := make(chan error, 1)
	go func() {
		buf := make([]byte, 1024)
		for {
			n, err := input.Read(buf)
			if n > 0 && bytes.IndexByte(buf[:n], detach) >= 0 {
				inputErr <- nil
				return
			}
			if err != nil {
				inputErr <- err
				return
			}
		}
	}()
	return inputErr
}

func sendExitStatus(ch ssh.Channel, status int) {
	payload := make([]byte, 4)
	binary.BigEndian.PutUint32(payload, uint32(status))
	_, _ = ch.SendRequest("exit-status", false, payload)
}
