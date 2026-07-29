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
	"sort"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/seriald"
)

type Server struct {
	cfg config.DaemonConfig
	hub *seriald.Hub
	ssh *ssh.ServerConfig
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
			status := s.execute(ctx, ch, ch, strings.Fields(payload.Command))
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
		args := strings.Fields(strings.TrimSpace(line))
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
	io.WriteString(ch, "Tab: autocomplete  Up/Down: history  Ctrl-C: cancel/follow detach  Ctrl-D: exit\r\n")
	io.WriteString(ch, "Type 'help' for commands or 'status' for ports.\r\n\r\n")
}

var shellCommands = []string{
	"help",
	"status",
	"list",
	"tail",
	"log",
	"global-log",
	"all-log",
	"unified-global-log",
	"attach",
	"console",
	"xmodem-send",
	"xmodem-receive",
	"ymodem-send",
	"ymodem-receive",
	"exit",
	"quit",
}

var followOptions = []string{"-f", "--follow"}

func (s *Server) completeShellLine(line string) completionResult {
	trailingSpace := strings.HasSuffix(line, " ")
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return completionResult{Candidates: shellCommands}
	}

	index := len(fields) - 1
	current := fields[index]
	if trailingSpace {
		index = len(fields)
		current = ""
	}

	if index == 0 {
		return completeToken(line, current, shellCommands, true)
	}

	cmd := fields[0]
	switch cmd {
	case "help", "?":
		return completeToken(line, current, shellCommands, false)
	case "tail", "log", "global-log", "all-log", "attach", "console", "monitor",
		"xmodem-send", "xmodem-receive", "ymodem-send", "ymodem-receive":
		if index == 1 {
			return completeToken(line, current, s.hub.Names(), true)
		}
		if isFollowCommand(cmd) && strings.HasPrefix(current, "-") {
			return completeToken(line, current, followOptions, true)
		}
	case "unified-global-log", "daemon-global-log":
		if strings.HasPrefix(current, "-") {
			return completeToken(line, current, followOptions, true)
		}
	}
	return completionResult{}
}

func isFollowCommand(cmd string) bool {
	switch cmd {
	case "log", "global-log", "all-log":
		return true
	default:
		return false
	}
}

func completeToken(line, current string, candidates []string, addSpace bool) completionResult {
	matches := matchingCandidates(current, candidates)
	if len(matches) == 0 {
		return completionResult{}
	}
	result := completionResult{Candidates: matches}
	completed := longestCommonPrefix(matches)
	if len(matches) == 1 {
		completed = matches[0]
	}
	if completed != "" && completed != current {
		result.Line = replaceCurrentToken(line, current, completed, len(matches) == 1 && addSpace)
	} else if len(matches) == 1 && addSpace && !strings.HasSuffix(line, " ") {
		result.Line = replaceCurrentToken(line, current, completed, true)
	}
	return result
}

func matchingCandidates(prefix string, candidates []string) []string {
	out := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		if strings.HasPrefix(candidate, prefix) {
			out = append(out, candidate)
		}
	}
	sort.Strings(out)
	return out
}

func longestCommonPrefix(values []string) string {
	if len(values) == 0 {
		return ""
	}
	prefix := values[0]
	for _, value := range values[1:] {
		for !strings.HasPrefix(value, prefix) {
			if prefix == "" {
				return ""
			}
			prefix = prefix[:len(prefix)-1]
		}
	}
	return prefix
}

func replaceCurrentToken(line, current, completed string, addSpace bool) string {
	if strings.HasSuffix(line, " ") && current == "" {
		if addSpace {
			return line + completed + " "
		}
		return line + completed
	}
	at := strings.LastIndex(line, current)
	if at < 0 {
		if addSpace {
			return completed + " "
		}
		return completed
	}
	out := line[:at] + completed + line[at+len(current):]
	if addSpace && !strings.HasSuffix(out, " ") {
		out += " "
	}
	return out
}

func (s *Server) execute(ctx context.Context, ch ssh.Channel, input io.Reader, args []string) int {
	if len(args) == 0 {
		return 0
	}
	switch args[0] {
	case "help", "?":
		io.WriteString(ch, "Commands:\r\n  list|status                         list serial ports\r\n  tail <name> [bytes]                 show in-memory buffered log\r\n  log <name> [-f] [bytes]             read current per-boot log\r\n  global-log <name> [-f] [bytes]      read append-only raw log for one UART\r\n  unified-global-log [-f] [bytes]     read daemon-wide NDJSON UART log\r\n  attach <name>                       follow log; Ctrl-C detaches\r\n  console <name>                      read/write console; Ctrl-] detaches\r\n  xmodem-send <name> <file> [1k]      send file with XMODEM\r\n  xmodem-receive <name> <file>        receive file with XMODEM\r\n  ymodem-send <name> <file> [name]    send file with YMODEM\r\n  ymodem-receive <name> <dir>         receive file with YMODEM\r\n  exit                                close shell\r\n")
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
			fmt.Fprintf(ch, "%-16s %-12s %-3s baud=%-7d device=%s bytes=%d", st.Name, state, mode, st.Baud, st.Device, st.BytesRead)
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
		if len(args) != 2 {
			io.WriteString(ch, "usage: console <name>\r\n")
			return 2
		}
		p, ok := s.hub.Port(args[1])
		if !ok {
			io.WriteString(ch, "unknown serial port\r\n")
			return 1
		}
		if p.ReadOnly() {
			io.WriteString(ch, "serial port is configured read-only\r\n")
			return 1
		}
		if !p.BeginConsole() {
			io.WriteString(ch, "serial port already has an active writable console\r\n")
			return 1
		}
		defer p.EndConsole()
		return follow(ctx, ch, input, p, true)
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
		if err := p.XModemSend(ctx, data, oneK, nil); err != nil {
			fmt.Fprintf(ch, "xmodem send failed: %v\r\n", err)
			return 1
		}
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
		data, err := p.XModemReceive(ctx)
		if err != nil {
			fmt.Fprintf(ch, "xmodem receive failed: %v\r\n", err)
			return 1
		}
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
		if err := p.YModemSend(ctx, data, filename); err != nil {
			fmt.Fprintf(ch, "ymodem send failed: %v\r\n", err)
			return 1
		}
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
		filename, data, err := p.YModemReceive(ctx)
		if err != nil {
			fmt.Fprintf(ch, "ymodem receive failed: %v\r\n", err)
			return 1
		}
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
