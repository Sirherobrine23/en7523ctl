package webserver

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	rootfs "sirherobrine23.com.br/airoha_en7523/en7523ctl"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/bootpd"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/modemcmd"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/seriald"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/tftpd"
)

type Server struct {
	cfg     config.WebConfig
	hub     *seriald.Hub
	tftp    *tftpd.Server
	netboot *bootpd.Server

	rootCtx context.Context
	watches *watchManager
}

type apiError struct {
	Error string `json:"error"`
}

type wsEvent struct {
	Type           string `json:"type"`
	Error          string `json:"error,omitempty"`
	Port           string `json:"port,omitempty"`
	SharedWrite    bool   `json:"shared_write,omitempty"`
	TransferActive bool   `json:"transfer_active,omitempty"`
}

func New(cfg config.WebConfig, hub *seriald.Hub) (*Server, error) {
	if hub == nil {
		return nil, errors.New("web server requires a serial hub")
	}
	if cfg.Listen == "" {
		cfg.Listen = "127.0.0.1:8080"
	}
	if cfg.MaxUploadBytes <= 0 {
		cfg.MaxUploadBytes = 256 << 20
	}
	if cfg.SessionTimeout.Duration <= 0 {
		cfg.SessionTimeout.Duration = 30 * time.Minute
	}
	if cfg.MCP.Path == "" {
		cfg.MCP.Path = "/mcp"
	}
	if !strings.HasPrefix(cfg.MCP.Path, "/") {
		cfg.MCP.Path = "/" + cfg.MCP.Path
	}
	if cfg.MCP.MaxReadBytes <= 0 {
		cfg.MCP.MaxReadBytes = 64 << 10
	}
	if cfg.MCP.MaxWait.Duration <= 0 {
		cfg.MCP.MaxWait.Duration = 30 * time.Second
	}
	if cfg.Token == "" && !loopbackListen(cfg.Listen) {
		return nil, fmt.Errorf("web.listen %q is not loopback; configure web.token before exposing UART write access", cfg.Listen)
	}
	return &Server{cfg: cfg, hub: hub, watches: newWatchManager()}, nil
}

func loopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// AttachTFTP exposes the daemon TFTP server to MCP read-only inspection tools
// and netboot temporary file overrides.
func (s *Server) AttachTFTP(server *tftpd.Server) { s.tftp = server }

// AttachNetboot exposes the daemon BOOTP/DHCP server to the HTTP API.
func (s *Server) AttachNetboot(server *bootpd.Server) { s.netboot = server }

// Handler returns the configured HTTP handler for the web/API server.
func (s *Server) Handler() http.Handler { return s.handler() }

func (s *Server) handler() http.Handler {
	mux := http.NewServeMux()
	if s.cfg.MCP.Enabled {
		mux.HandleFunc(s.cfg.MCP.Path, s.auth(s.newMCPHandler().ServeHTTP))
		mux.HandleFunc("GET /api/mcp/events", s.auth(s.handleMCPEvents))
	}
	if s.cfg.Enabled {
		mux.HandleFunc("GET /api/ports", s.auth(s.handlePorts))
		mux.HandleFunc("GET /api/ports/{name}/ws", s.auth(s.handleWebSocket))
		mux.HandleFunc("GET /api/ports/{name}/read", s.auth(s.handleRead))
		mux.HandleFunc("POST /api/ports/{name}/write", s.auth(s.handleWrite))
		mux.HandleFunc("POST /api/ports/{name}/transfer/send", s.auth(s.handleTransferSend))
		mux.HandleFunc("POST /api/ports/{name}/transfer/receive", s.auth(s.handleTransferReceive))
		mux.HandleFunc("GET /api/netboot", s.auth(s.handleNetbootStatus))
		mux.HandleFunc("PUT /api/netboot/file", s.auth(s.handleNetbootSetFile))
		mux.HandleFunc("DELETE /api/netboot/file", s.auth(s.handleNetbootResetFile))
		mux.Handle("GET /src/node_modules/", http.StripPrefix("/src/node_modules", http.FileServerFS(rootfs.NodeModules)))
		// Keep the static fallback less specific than MCP in both path and method.
		mux.Handle("/", http.FileServerFS(rootfs.StaticFolder))
	}
	return mux
}

func (s *Server) Serve(ctx context.Context) error {
	s.rootCtx = ctx
	mux := s.handler()
	ln, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		return err
	}
	defer ln.Close()
	httpServer := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()
	log.Printf("web serial server listening on http://%s (ui=%t websocket=true shared_write=true mcp=%t path=%s)", s.cfg.Listen, s.cfg.Enabled, s.cfg.MCP.Enabled, s.cfg.MCP.Path)
	err = httpServer.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) || ctx.Err() != nil {
		return nil
	}
	return err
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.Token != "" {
			token := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			if token == "" {
				token = r.URL.Query().Get("token")
			}
			if subtle.ConstantTimeCompare([]byte(token), []byte(s.cfg.Token)) != 1 {
				w.Header().Set("WWW-Authenticate", `Bearer realm="en7523ctl"`)
				writeJSON(w, http.StatusUnauthorized, apiError{Error: "unauthorized"})
				return
			}
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) port(name string) (*seriald.ManagedPort, bool) { return s.hub.Port(name) }

func (s *Server) handlePorts(w http.ResponseWriter, r *http.Request) {
	out := make([]seriald.PortStatus, 0, len(s.hub.Names()))
	for _, name := range s.hub.Names() {
		p, _ := s.hub.Port(name)
		out = append(out, p.Status())
	}
	writeJSON(w, http.StatusOK, map[string]any{"ports": out})
}

// handleWebSocket is the interactive terminal transport. UART RX is broadcast
// independently to every connected browser; UART TX from every browser is
// accepted and serialized at the serial.Port write boundary. The only global
// write exclusion is seriald's XMODEM/YMODEM transfer lease.
func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	p, ok := s.port(name)
	if !ok {
		writeJSON(w, http.StatusNotFound, apiError{Error: "unknown serial port"})
		return
	}

	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(1 << 20)

	parent := s.rootCtx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	updates, unsubscribe := p.Subscribe()
	defer unsubscribe()

	if snapshot := p.Tail(64 << 10); len(snapshot) > 0 {
		if err := c.Write(ctx, websocket.MessageBinary, snapshot); err != nil {
			return
		}
	}
	_ = s.writeWSEvent(ctx, c, wsEvent{Type: "ready", Port: name, SharedWrite: true, TransferActive: p.TransferActive()})

	readErr := make(chan error, 1)
	go func() {
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				readErr <- err
				return
			}
			if typ != websocket.MessageBinary && typ != websocket.MessageText {
				continue
			}
			if len(data) == 0 {
				continue
			}
			if _, err := p.Write(data); err != nil {
				_ = s.writeWSEvent(ctx, c, wsEvent{
					Type:           "write_error",
					Error:          err.Error(),
					Port:           name,
					SharedWrite:    true,
					TransferActive: p.TransferActive(),
				})
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			_ = c.Close(websocket.StatusGoingAway, "server shutting down")
			return
		case <-readErr:
			return
		case chunk, ok := <-updates:
			if !ok {
				_ = c.Close(websocket.StatusInternalError, "serial subscription closed")
				return
			}
			if err := c.Write(ctx, websocket.MessageBinary, chunk); err != nil {
				return
			}
		}
	}
}

func (s *Server) writeWSEvent(ctx context.Context, c *websocket.Conn, event wsEvent) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	return c.Write(ctx, websocket.MessageText, payload)
}

func parseUint64(s string) (uint64, error) {
	if s == "" {
		return 0, nil
	}
	return strconv.ParseUint(s, 10, 64)
}

func (s *Server) handleRead(w http.ResponseWriter, r *http.Request) {
	p, ok := s.port(r.PathValue("name"))
	if !ok {
		writeJSON(w, http.StatusNotFound, apiError{Error: "unknown serial port"})
		return
	}
	cursor, err := parseUint64(r.URL.Query().Get("cursor"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "invalid cursor"})
		return
	}
	max := 4096
	if v := r.URL.Query().Get("max"); v != "" {
		max, err = strconv.Atoi(v)
		if err != nil || max < 1 || max > s.cfg.MCP.MaxReadBytes {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "invalid max"})
			return
		}
	}
	wait := time.Duration(0)
	if v := r.URL.Query().Get("wait_ms"); v != "" {
		ms, parseErr := strconv.Atoi(v)
		if parseErr != nil || ms < 0 {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "invalid wait_ms"})
			return
		}
		wait = min(time.Duration(ms)*time.Millisecond, s.cfg.MCP.MaxWait.Duration)
	}
	data, next, truncated, err := p.WaitReadSince(r.Context(), cursor, max, wait)
	if err != nil && !errors.Is(err, context.Canceled) {
		writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"base64": base64.StdEncoding.EncodeToString(data), "cursor": strconv.FormatUint(next, 10), "truncated": truncated})
}

func (s *Server) handleWrite(w http.ResponseWriter, r *http.Request) {
	p, ok := s.port(r.PathValue("name"))
	if !ok {
		writeJSON(w, http.StatusNotFound, apiError{Error: "unknown serial port"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	if len(body) > 1<<20 {
		writeJSON(w, http.StatusRequestEntityTooLarge, apiError{Error: "interactive write is limited to 1 MiB"})
		return
	}
	n, err := p.Write(body)
	if err != nil {
		status := http.StatusConflict
		if !errors.Is(err, seriald.ErrTransferBusy) {
			status = http.StatusBadGateway
		}
		writeJSON(w, status, apiError{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"written": n})
}

func (s *Server) handleTransferSend(w http.ResponseWriter, r *http.Request) {
	p, ok := s.port(r.PathValue("name"))
	if !ok {
		writeJSON(w, http.StatusNotFound, apiError{Error: "unknown serial port"})
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, s.cfg.MaxUploadBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	if int64(len(data)) > s.cfg.MaxUploadBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, apiError{Error: "file exceeds web.max_upload_bytes"})
		return
	}
	protocol := strings.ToLower(r.URL.Query().Get("protocol"))
	if protocol != "xmodem" && protocol != "ymodem" {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "protocol must be xmodem or ymodem"})
		return
	}
	filename := path.Base(r.URL.Query().Get("filename"))
	if filename == "." || filename == "" {
		filename = "transfer.bin"
	}

	lease, err := p.AcquireTransfer(r.Context())
	if err != nil {
		writeJSON(w, http.StatusConflict, apiError{Error: err.Error()})
		return
	}
	defer lease.Release()

	w.Header().Set("Content-Type", "application/x-ndjson")
	flusher, _ := w.(http.Flusher)
	progress := func(done, total int64) {
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "progress", "bytes": done, "total": total})
		if flusher != nil {
			flusher.Flush()
		}
	}
	commands := modemcmd.Commands{PreSend: r.URL.Query().Get("pre_send"), PostSend: r.URL.Query().Get("post_send")}
	if protocol == "xmodem" {
		err = lease.XModemSendWithCommands(r.Context(), data, r.URL.Query().Get("one_k") == "1", commands, progress)
	} else {
		err = lease.YModemSendWithCommands(r.Context(), data, filename, commands, progress)
	}
	if err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "done", "bytes": len(data), "filename": filename})
}

func (s *Server) handleTransferReceive(w http.ResponseWriter, r *http.Request) {
	p, ok := s.port(r.PathValue("name"))
	if !ok {
		writeJSON(w, http.StatusNotFound, apiError{Error: "unknown serial port"})
		return
	}
	protocol := strings.ToLower(r.URL.Query().Get("protocol"))
	if protocol != "xmodem" && protocol != "ymodem" {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "protocol must be xmodem or ymodem"})
		return
	}

	lease, err := p.AcquireTransfer(r.Context())
	if err != nil {
		writeJSON(w, http.StatusConflict, apiError{Error: err.Error()})
		return
	}
	defer lease.Release()

	var filename string
	var data []byte
	if protocol == "xmodem" {
		filename = "xmodem-receive.bin"
		data, err = lease.XModemReceive(r.Context(), nil)
	} else {
		filename, data, err = lease.YModemReceive(r.Context(), nil)
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, apiError{Error: err.Error()})
		return
	}
	filename = path.Base(filename)
	if filename == "." || filename == "" || filename == "/" {
		filename = protocol + "-receive.bin"
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	w.Header().Set("X-Transfer-Filename", filename)
	_, _ = w.Write(data)
}
