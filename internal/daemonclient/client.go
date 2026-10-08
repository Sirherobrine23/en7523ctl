package daemonclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/coder/websocket"
	"golang.org/x/term"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/modemcmd"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/seriald"
)

const DefaultHost = "http://127.0.0.1:8080"

// Client talks to an en7523ctl daemon over the Web/API listener. File paths are
// deliberately resolved by the caller/client process; the daemon only receives
// file contents, so relative paths naturally refer to the client's current
// working directory.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

type apiError struct {
	Error string `json:"error"`
}

type transferEvent struct {
	Type     string `json:"type"`
	Bytes    int64  `json:"bytes"`
	Total    int64  `json:"total"`
	Filename string `json:"filename"`
	Error    string `json:"error"`
}

type wsEvent struct {
	Type           string `json:"type"`
	Error          string `json:"error"`
	Port           string `json:"port"`
	SharedWrite    bool   `json:"shared_write"`
	TransferActive bool   `json:"transfer_active"`
}

func NormalizeHost(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultHost, nil
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("unsupported daemon URL scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return "", errors.New("daemon URL requires a host")
	}

	// A daemon often listens on a wildcard address. For a local client, map the
	// wildcard to loopback rather than attempting to connect to 0.0.0.0/[::].
	hostname := u.Hostname()
	if hostname == "0.0.0.0" || hostname == "::" || hostname == "" {
		port := u.Port()
		if port == "" {
			if u.Scheme == "https" {
				port = "443"
			} else {
				port = "80"
			}
		}
		u.Host = net.JoinHostPort("127.0.0.1", port)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func New(host, token string) (*Client, error) {
	base, err := NormalizeHost(host)
	if err != nil {
		return nil, err
	}
	return &Client{BaseURL: base, Token: token, HTTP: &http.Client{}}, nil
}

func (c *Client) request(ctx context.Context, method, endpoint string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+endpoint, body)
	if err != nil {
		return nil, err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	return c.HTTP.Do(req)
}

func decodeHTTPError(resp *http.Response) error {
	defer resp.Body.Close()
	var envelope apiError
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&envelope); err == nil && envelope.Error != "" {
		return fmt.Errorf("daemon: %s", envelope.Error)
	}
	return fmt.Errorf("daemon: HTTP %s", resp.Status)
}

func (c *Client) Ports(ctx context.Context) ([]seriald.PortStatus, error) {
	resp, err := c.request(ctx, http.MethodGet, "/api/ports", nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, decodeHTTPError(resp)
	}
	defer resp.Body.Close()
	var out struct {
		Ports []seriald.PortStatus `json:"ports"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out.Ports, nil
}

// SendFile uploads a local file to the daemon and then follows the daemon's
// serial transfer progress stream. protocol is "xmodem" or "ymodem".
func (c *Client) SendFile(ctx context.Context, port, filename, protocol, remoteName string, oneK bool, progress func(done, total int64)) error {
	return c.SendFileWithCommands(ctx, port, filename, protocol, remoteName, oneK, modemcmd.Commands{}, progress)
}

// SendFileWithCommands expands local-file templates and sends UART commands
// inside the daemon's exclusive transfer session.
func (c *Client) SendFileWithCommands(ctx context.Context, port, filename, protocol, remoteName string, oneK bool, commands modemcmd.Commands, progress func(done, total int64)) error {
	file, err := os.Open(filename)
	if err != nil {
		return err
	}
	defer file.Close()

	query := url.Values{}
	query.Set("protocol", protocol)
	name := remoteName
	if name == "" {
		name = filepath.Base(filename)
	}
	query.Set("filename", name)
	if commands.PreSend != "" || commands.PostSend != "" {
		st, err := file.Stat()
		if err != nil {
			return err
		}
		commands, err = commands.Expand(filename, name, st.Size())
		if err != nil {
			return err
		}
		query.Set("pre_send", commands.PreSend)
		query.Set("post_send", commands.PostSend)
	}
	if oneK {
		query.Set("one_k", "1")
	}
	endpoint := "/api/ports/" + url.PathEscape(port) + "/transfer/send?" + query.Encode()
	resp, err := c.request(ctx, http.MethodPost, endpoint, file)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return decodeHTTPError(resp)
	}
	defer resp.Body.Close()

	scanner := bufio.NewScanner(resp.Body)
	// Progress records are tiny, but leave room for future diagnostics.
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		var event transferEvent
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return fmt.Errorf("decode daemon transfer event: %w", err)
		}
		switch event.Type {
		case "progress":
			if progress != nil {
				progress(event.Bytes, event.Total)
			}
		case "error":
			if event.Error == "" {
				event.Error = "serial transfer failed"
			}
			return errors.New(event.Error)
		case "done":
			if progress != nil && event.Bytes > 0 {
				progress(event.Bytes, event.Bytes)
			}
			return nil
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return errors.New("daemon closed the transfer stream before a done event")
}

// ReceiveFile performs a modem receive in the daemon and writes the result in
// the client process. For YMODEM, destination may be a directory and the remote
// filename is preserved. The final local path is returned.
func (c *Client) ReceiveFile(ctx context.Context, port, protocol, destination string) (string, int64, error) {
	query := url.Values{}
	query.Set("protocol", protocol)
	endpoint := "/api/ports/" + url.PathEscape(port) + "/transfer/receive?" + query.Encode()
	resp, err := c.request(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return "", 0, err
	}
	if resp.StatusCode/100 != 2 {
		return "", 0, decodeHTTPError(resp)
	}
	defer resp.Body.Close()

	remoteName := filepath.Base(strings.TrimSpace(resp.Header.Get("X-Transfer-Filename")))
	if remoteName == "." || remoteName == "" {
		remoteName = protocol + "-receive.bin"
	}
	localPath := destination
	if protocol == "ymodem" {
		if localPath == "" {
			localPath = "."
		}
		localPath = filepath.Join(localPath, remoteName)
	} else if localPath == "" {
		localPath = remoteName
	}

	out, err := os.Create(localPath)
	if err != nil {
		return "", 0, err
	}
	n, copyErr := io.Copy(out, resp.Body)
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(localPath)
		return "", n, copyErr
	}
	if closeErr != nil {
		return "", n, closeErr
	}
	return localPath, n, nil
}

// Console attaches stdin/stdout to the daemon WebSocket transport. Binary
// frames are UART bytes. Ctrl-] is a local detach escape and is not forwarded.
func (c *Client) Console(ctx context.Context, port string, stdin *os.File, stdout, stderr io.Writer) error {
	base, err := url.Parse(c.BaseURL)
	if err != nil {
		return err
	}
	switch base.Scheme {
	case "http":
		base.Scheme = "ws"
	case "https":
		base.Scheme = "wss"
	default:
		return fmt.Errorf("unsupported daemon URL scheme %q", base.Scheme)
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/api/ports/" + url.PathEscape(port) + "/ws"

	headers := http.Header{}
	if c.Token != "" {
		headers.Set("Authorization", "Bearer "+c.Token)
	}
	conn, resp, err := websocket.Dial(ctx, base.String(), &websocket.DialOptions{HTTPHeader: headers})
	if err != nil {
		if resp != nil {
			return fmt.Errorf("daemon websocket: HTTP %s: %w", resp.Status, err)
		}
		return err
	}
	defer conn.CloseNow()
	conn.SetReadLimit(2 << 20)

	var oldState *term.State
	fd := int(stdin.Fd())
	if term.IsTerminal(fd) {
		oldState, err = term.MakeRaw(fd)
		if err != nil {
			return err
		}
		defer term.Restore(fd, oldState)
		fmt.Fprint(stderr, "[console] connected; Ctrl-] detaches\r\n")
	}

	consoleCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errCh := make(chan error, 2)

	go func() {
		buf := make([]byte, 4096)
		for {
			n, readErr := stdin.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				if idx := bytes.IndexByte(chunk, 0x1d); idx >= 0 { // Ctrl-]
					if idx > 0 {
						if err := conn.Write(consoleCtx, websocket.MessageBinary, chunk[:idx]); err != nil {
							errCh <- err
							return
						}
					}
					errCh <- nil
					return
				}
				if err := conn.Write(consoleCtx, websocket.MessageBinary, chunk); err != nil {
					errCh <- err
					return
				}
			}
			if readErr != nil {
				if errors.Is(readErr, io.EOF) {
					errCh <- nil
				} else {
					errCh <- readErr
				}
				return
			}
		}
	}()

	go func() {
		for {
			typ, data, readErr := conn.Read(consoleCtx)
			if readErr != nil {
				errCh <- readErr
				return
			}
			switch typ {
			case websocket.MessageBinary:
				if _, err := stdout.Write(data); err != nil {
					errCh <- err
					return
				}
			case websocket.MessageText:
				var event wsEvent
				if err := json.Unmarshal(data, &event); err == nil {
					if event.Type == "write_error" && event.Error != "" {
						fmt.Fprintf(stderr, "\r\n[console] write rejected: %s\r\n", event.Error)
					}
				}
			}
		}
	}()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-errCh:
		cancel()
		if err == nil {
			return nil
		}
		status := websocket.CloseStatus(err)
		if status == websocket.StatusNormalClosure || status == websocket.StatusGoingAway {
			return nil
		}
		return err
	}
}

// ParsePortStatus formats a compact Docker-like row without requiring callers
// to duplicate state/transfer handling.
func ParsePortStatus(st seriald.PortStatus) string {
	state := "down"
	if st.Connected {
		state = "up"
	}
	mode := "rw"
	if st.ReadOnly {
		mode = "ro"
	}
	transfer := "idle"
	if st.TransferActive {
		transfer = "active"
	}
	return strings.Join([]string{
		st.Name,
		state,
		mode,
		"transfer=" + transfer,
		"baud=" + strconv.Itoa(st.Baud),
		"device=" + st.Device,
	}, "\t")
}
