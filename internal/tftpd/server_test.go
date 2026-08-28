package tftpd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
)

func TestMain(m *testing.M) {
	log.SetOutput(io.Discard)
	os.Exit(m.Run())
}

func testConfig(root string) config.TFTPConfig {
	return config.TFTPConfig{
		Listen:    "127.0.0.1:0",
		Root:      root,
		BlockSize: 1428,
		Timeout:   config.Duration{Duration: 300 * time.Millisecond},
		Retries:   3,
	}
}

func startServer(t *testing.T, cfg config.TFTPConfig) *Server {
	t.Helper()
	srv, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := srv.Listen(); err != nil {
		t.Fatalf("Listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("tftp server did not stop")
		}
	})
	return srv
}

// client is a minimal TFTP client. It keeps an unconnected socket so it can
// latch onto the transfer ID chosen by the server for the reply.
type client struct {
	t        *testing.T
	conn     *net.UDPConn
	server   *net.UDPAddr
	peer     *net.UDPAddr
	deadline time.Duration
}

func newClient(t *testing.T, addr string) *client {
	t.Helper()
	server, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return &client{t: t, conn: conn, server: server, deadline: 3 * time.Second}
}

func (c *client) send(pkt []byte) {
	c.t.Helper()
	target := c.peer
	if target == nil {
		target = c.server
	}
	if _, err := c.conn.WriteToUDP(pkt, target); err != nil {
		c.t.Fatalf("send: %v", err)
	}
}

func (c *client) receive() ([]byte, error) {
	buf := make([]byte, 65535)
	if err := c.conn.SetReadDeadline(time.Now().Add(c.deadline)); err != nil {
		return nil, err
	}
	n, from, err := c.conn.ReadFromUDP(buf)
	if err != nil {
		return nil, err
	}
	c.peer = from
	pkt := buf[:n]
	if code, message, ok := parseError(pkt); ok {
		return nil, &remoteError{Code: code, Message: message}
	}
	return pkt, nil
}

// download performs a read request and returns the file and the accepted
// options.
func (c *client) download(filename, mode string, options []option) ([]byte, map[string]string, error) {
	c.send(encodeRequest(opRRQ, filename, mode, options))
	blockSize := defaultBlockSize
	accepted := map[string]string{}

	pkt, err := c.receive()
	if err != nil {
		return nil, nil, err
	}
	if op, _ := packetOpcode(pkt); op == opOACK {
		list, err := parseOACK(pkt)
		if err != nil {
			return nil, nil, err
		}
		for _, opt := range list {
			accepted[opt.Name] = opt.Value
			if opt.Name == "blksize" {
				if value, err := strconv.Atoi(opt.Value); err == nil {
					blockSize = value
				}
			}
		}
		c.send(encodeAck(0))
		if pkt, err = c.receive(); err != nil {
			return nil, accepted, err
		}
	}

	var data []byte
	expected := uint16(1)
	for {
		block, payload, ok := parseData(pkt)
		if !ok {
			return nil, accepted, errors.New("expected a DATA packet")
		}
		if block != expected {
			return nil, accepted, errors.New("unexpected block number")
		}
		data = append(data, payload...)
		c.send(encodeAck(block))
		if len(payload) < blockSize {
			return data, accepted, nil
		}
		expected++
		if pkt, err = c.receive(); err != nil {
			return nil, accepted, err
		}
	}
}

// upload performs a write request.
func (c *client) upload(filename, mode string, data []byte, options []option) (map[string]string, error) {
	c.send(encodeRequest(opWRQ, filename, mode, options))
	blockSize := defaultBlockSize
	accepted := map[string]string{}

	pkt, err := c.receive()
	if err != nil {
		return nil, err
	}
	switch op, _ := packetOpcode(pkt); op {
	case opOACK:
		list, err := parseOACK(pkt)
		if err != nil {
			return nil, err
		}
		for _, opt := range list {
			accepted[opt.Name] = opt.Value
			if opt.Name == "blksize" {
				if value, err := strconv.Atoi(opt.Value); err == nil {
					blockSize = value
				}
			}
		}
	case opAck:
		if block, _ := parseAck(pkt); block != 0 {
			return nil, errors.New("expected ACK 0")
		}
	default:
		return nil, errors.New("unexpected reply to WRQ")
	}

	block := uint16(0)
	for offset := 0; ; offset += blockSize {
		end := min(offset+blockSize, len(data))
		block++
		c.send(encodeData(block, data[offset:end]))
		pkt, err := c.receive()
		if err != nil {
			return accepted, err
		}
		ack, ok := parseAck(pkt)
		if !ok || ack != block {
			return accepted, errors.New("missing acknowledgement")
		}
		if end-offset < blockSize {
			return accepted, nil
		}
	}
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	buf := make([]byte, n)
	source := rand.New(rand.NewSource(int64(n)))
	if _, err := source.Read(buf); err != nil {
		t.Fatalf("random data: %v", err)
	}
	return buf
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadFileWithoutOptions(t *testing.T) {
	root := t.TempDir()
	want := randomBytes(t, 4096+123)
	writeFile(t, filepath.Join(root, "image.bin"), want)

	srv := startServer(t, testConfig(root))
	got, accepted, err := newClient(t, srv.Addr()).download("image.bin", modeOctet, nil)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if len(accepted) != 0 {
		t.Fatalf("unexpected option acknowledgement: %v", accepted)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("downloaded %d bytes, want %d", len(got), len(want))
	}
}

func TestReadFileWithOptions(t *testing.T) {
	root := t.TempDir()
	want := randomBytes(t, 40000)
	writeFile(t, filepath.Join(root, "en7523", "openwrt.bin"), want)

	srv := startServer(t, testConfig(root))
	got, accepted, err := newClient(t, srv.Addr()).download("/en7523/openwrt.bin", modeOctet, []option{
		{Name: "blksize", Value: "1024"},
		{Name: "tsize", Value: "0"},
		{Name: "timeout", Value: "2"},
		{Name: "windowsize", Value: "4"},
	})
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if accepted["blksize"] != "1024" {
		t.Fatalf("blksize = %q", accepted["blksize"])
	}
	if accepted["tsize"] != strconv.Itoa(len(want)) {
		t.Fatalf("tsize = %q, want %d", accepted["tsize"], len(want))
	}
	if accepted["timeout"] != "2" {
		t.Fatalf("timeout = %q", accepted["timeout"])
	}
	if _, ok := accepted["windowsize"]; ok {
		t.Fatal("windowsize must not be acknowledged")
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("downloaded %d bytes, want %d", len(got), len(want))
	}
}

func TestReadClampsBlockSize(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "image.bin"), randomBytes(t, 3000))

	cfg := testConfig(root)
	cfg.BlockSize = 512
	srv := startServer(t, cfg)
	_, accepted, err := newClient(t, srv.Addr()).download("image.bin", modeOctet, []option{{Name: "blksize", Value: "8192"}})
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if accepted["blksize"] != "512" {
		t.Fatalf("blksize = %q, want the configured maximum", accepted["blksize"])
	}
}

func TestReadExactBlockMultiple(t *testing.T) {
	root := t.TempDir()
	want := randomBytes(t, 1024)
	writeFile(t, filepath.Join(root, "image.bin"), want)

	srv := startServer(t, testConfig(root))
	got, _, err := newClient(t, srv.Addr()).download("image.bin", modeOctet, []option{{Name: "blksize", Value: "512"}})
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("downloaded %d bytes, want %d", len(got), len(want))
	}
}

func TestReadEmptyFile(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "empty.bin"), nil)

	srv := startServer(t, testConfig(root))
	got, _, err := newClient(t, srv.Addr()).download("empty.bin", modeOctet, nil)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("downloaded %d bytes, want 0", len(got))
	}
}

func TestReadNetascii(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "notes.txt"), []byte("first\nsecond\n"))

	srv := startServer(t, testConfig(root))
	got, accepted, err := newClient(t, srv.Addr()).download("notes.txt", modeNetascii, []option{{Name: "tsize", Value: "0"}})
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if want := []byte("first\r\nsecond\r\n"); !bytes.Equal(got, want) {
		t.Fatalf("downloaded %q, want %q", got, want)
	}
	if _, ok := accepted["tsize"]; ok {
		t.Fatal("tsize must not be acknowledged for netascii")
	}
}

func TestReadMissingFile(t *testing.T) {
	srv := startServer(t, testConfig(t.TempDir()))
	_, _, err := newClient(t, srv.Addr()).download("missing.bin", modeOctet, nil)
	var peer *remoteError
	if !errors.As(err, &peer) || peer.Code != errFileNotFound {
		t.Fatalf("error = %v, want file not found", err)
	}
}

func TestReadRejectsTraversal(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	writeFile(t, filepath.Join(root, "keep.bin"), []byte("keep"))
	writeFile(t, filepath.Join(base, "secret.bin"), []byte("secret"))

	srv := startServer(t, testConfig(root))
	_, _, err := newClient(t, srv.Addr()).download("../secret.bin", modeOctet, nil)
	var peer *remoteError
	if !errors.As(err, &peer) || peer.Code != errAccessViolation {
		t.Fatalf("error = %v, want access violation", err)
	}
}

func TestReadRejectsUnsupportedMode(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "image.bin"), []byte("data"))

	srv := startServer(t, testConfig(root))
	_, _, err := newClient(t, srv.Addr()).download("image.bin", "mail", nil)
	var peer *remoteError
	if !errors.As(err, &peer) || peer.Code != errIllegalOperation {
		t.Fatalf("error = %v, want illegal operation", err)
	}
}

func TestWriteRejectedWhenReadOnly(t *testing.T) {
	srv := startServer(t, testConfig(t.TempDir()))
	_, err := newClient(t, srv.Addr()).upload("dump.bin", modeOctet, []byte("data"), nil)
	var peer *remoteError
	if !errors.As(err, &peer) || peer.Code != errAccessViolation {
		t.Fatalf("error = %v, want access violation", err)
	}
}

func TestWriteFile(t *testing.T) {
	root := t.TempDir()
	cfg := testConfig(root)
	cfg.Writable = true
	srv := startServer(t, cfg)

	want := randomBytes(t, 5000)
	accepted, err := newClient(t, srv.Addr()).upload("dump.bin", modeOctet, want, []option{
		{Name: "blksize", Value: "1024"},
		{Name: "tsize", Value: strconv.Itoa(len(want))},
	})
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if accepted["tsize"] != strconv.Itoa(len(want)) {
		t.Fatalf("tsize = %q", accepted["tsize"])
	}

	got, err := os.ReadFile(filepath.Join(root, "dump.bin"))
	if err != nil {
		t.Fatalf("read uploaded file: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("stored %d bytes, want %d", len(got), len(want))
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("temporary files were left behind: %v", entries)
	}
}

func TestWriteRefusesOverwrite(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "dump.bin"), []byte("original"))
	cfg := testConfig(root)
	cfg.Writable = true
	srv := startServer(t, cfg)

	_, err := newClient(t, srv.Addr()).upload("dump.bin", modeOctet, []byte("replacement"), nil)
	var peer *remoteError
	if !errors.As(err, &peer) || peer.Code != errFileExists {
		t.Fatalf("error = %v, want file exists", err)
	}
	got, err := os.ReadFile(filepath.Join(root, "dump.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "original" {
		t.Fatalf("file was replaced: %q", got)
	}
}

func TestWriteAllowsOverwrite(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "dump.bin"), []byte("original"))
	cfg := testConfig(root)
	cfg.Writable = true
	cfg.AllowOverwrite = true
	srv := startServer(t, cfg)

	if _, err := newClient(t, srv.Addr()).upload("dump.bin", modeOctet, []byte("replacement"), nil); err != nil {
		t.Fatalf("upload: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(root, "dump.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "replacement" {
		t.Fatalf("file = %q", got)
	}
}

func TestWriteCreatesDirectories(t *testing.T) {
	root := t.TempDir()
	cfg := testConfig(root)
	cfg.Writable = true
	cfg.CreateDirs = true
	srv := startServer(t, cfg)

	if _, err := newClient(t, srv.Addr()).upload("dumps/en7523/nand.bin", modeOctet, []byte("dump"), nil); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "dumps", "en7523", "nand.bin")); err != nil {
		t.Fatalf("uploaded file missing: %v", err)
	}
}

func TestWriteRejectsMissingDirectory(t *testing.T) {
	cfg := testConfig(t.TempDir())
	cfg.Writable = true
	srv := startServer(t, cfg)

	_, err := newClient(t, srv.Addr()).upload("dumps/nand.bin", modeOctet, []byte("dump"), nil)
	var peer *remoteError
	if !errors.As(err, &peer) || peer.Code != errFileNotFound {
		t.Fatalf("error = %v, want file not found", err)
	}
}

func TestWriteEnforcesMaxFileSize(t *testing.T) {
	root := t.TempDir()
	cfg := testConfig(root)
	cfg.Writable = true
	cfg.MaxFileSize = 1024
	srv := startServer(t, cfg)

	_, err := newClient(t, srv.Addr()).upload("dump.bin", modeOctet, randomBytes(t, 4096), []option{
		{Name: "tsize", Value: "4096"},
	})
	var peer *remoteError
	if !errors.As(err, &peer) || peer.Code != errDiskFull {
		t.Fatalf("error = %v, want disk full", err)
	}

	// The limit must also hold when the client does not announce tsize.
	_, err = newClient(t, srv.Addr()).upload("dump2.bin", modeOctet, randomBytes(t, 4096), nil)
	if !errors.As(err, &peer) || peer.Code != errDiskFull {
		t.Fatalf("error = %v, want disk full", err)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Fatalf("rejected uploads left files behind: %v", entries)
	}
}

func TestWriteNetascii(t *testing.T) {
	root := t.TempDir()
	cfg := testConfig(root)
	cfg.Writable = true
	srv := startServer(t, cfg)

	if _, err := newClient(t, srv.Addr()).upload("notes.txt", modeNetascii, []byte("first\r\nsecond\r\n"), nil); err != nil {
		t.Fatalf("upload: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(root, "notes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "first\nsecond\n"; string(got) != want {
		t.Fatalf("stored %q, want %q", got, want)
	}
}

func TestStatsAndRecentTransfers(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "image.bin"), randomBytes(t, 2048))
	cfg := testConfig(root)
	cfg.Writable = true
	srv := startServer(t, cfg)

	if _, _, err := newClient(t, srv.Addr()).download("image.bin", modeOctet, nil); err != nil {
		t.Fatalf("download: %v", err)
	}
	if _, err := newClient(t, srv.Addr()).upload("dump.bin", modeOctet, randomBytes(t, 700), nil); err != nil {
		t.Fatalf("upload: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		stats := srv.Stats()
		if stats.BytesSent == 2048 && stats.BytesReceived == 700 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("stats = %+v", stats)
		}
		time.Sleep(10 * time.Millisecond)
	}

	recent := srv.Recent()
	if len(recent) != 2 {
		t.Fatalf("recent transfers = %d, want 2", len(recent))
	}
	if recent[0].Operation != "read" || recent[1].Operation != "write" {
		t.Fatalf("recent = %+v", recent)
	}
	if !recent[0].Done || recent[0].Error != "" {
		t.Fatalf("read transfer = %+v", recent[0])
	}
}

func TestBlockNumberWrapAround(t *testing.T) {
	if testing.Short() {
		t.Skip("wrap-around transfer is slow")
	}
	root := t.TempDir()
	// 8-byte blocks make the 16-bit block counter wrap after 65535 blocks.
	want := randomBytes(t, 8*65600)
	writeFile(t, filepath.Join(root, "big.bin"), want)

	cfg := testConfig(root)
	cfg.BlockSize = 8
	srv := startServer(t, cfg)

	got, _, err := newClient(t, srv.Addr()).download("big.bin", modeOctet, []option{{Name: "blksize", Value: "8"}})
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("downloaded %d bytes, want %d", len(got), len(want))
	}
}

func TestListAndRelativePath(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "image.bin"), []byte("image"))
	writeFile(t, filepath.Join(root, "en7523", "uboot.bin"), []byte("uboot"))

	srv, err := New(testConfig(root))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	entries, err := srv.List("")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %+v", entries)
	}
	sub, err := srv.List("en7523")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(sub) != 1 || sub[0].Name != "uboot.bin" || sub[0].Size != 5 {
		t.Fatalf("sub = %+v", sub)
	}
	if _, err := srv.List("../"); err == nil {
		t.Fatal("expected traversal to be rejected")
	}
	if got := srv.RelativePath(filepath.Join(root, "en7523", "uboot.bin")); got != filepath.Join("en7523", "uboot.bin") {
		t.Fatalf("RelativePath = %q", got)
	}
}

func TestNewRejectsMissingRoot(t *testing.T) {
	cfg := testConfig(filepath.Join(t.TempDir(), "missing"))
	if _, err := New(cfg); err == nil {
		t.Fatal("expected an error for a missing root directory")
	}
	cfg.CreateDirs = true
	if _, err := New(cfg); err != nil {
		t.Fatalf("New with create_dirs: %v", err)
	}
}

func boolPtr(value bool) *bool { return &value }

func TestRecursiveLookupFindsNestedFile(t *testing.T) {
	root := t.TempDir()
	want := randomBytes(t, 1500)
	writeFile(t, filepath.Join(root, "builds", "2026-08", "openwrt.bin"), want)

	srv := startServer(t, testConfig(root))
	got, _, err := newClient(t, srv.Addr()).download("openwrt.bin", modeOctet, nil)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("downloaded %d bytes, want %d", len(got), len(want))
	}
}

func TestRecursiveLookupMatchesPathSuffix(t *testing.T) {
	root := t.TempDir()
	want := randomBytes(t, 900)
	writeFile(t, filepath.Join(root, "builds", "en7523", "uboot.bin"), want)
	writeFile(t, filepath.Join(root, "builds", "en7528", "uboot.bin"), randomBytes(t, 800))

	srv := startServer(t, testConfig(root))
	got, _, err := newClient(t, srv.Addr()).download("en7523/uboot.bin", modeOctet, nil)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("the suffix match returned the wrong file")
	}
}

func TestRecursiveLookupPrefersShallowestMatch(t *testing.T) {
	root := t.TempDir()
	want := randomBytes(t, 700)
	writeFile(t, filepath.Join(root, "images", "openwrt.bin"), want)
	writeFile(t, filepath.Join(root, "images", "old", "archive", "openwrt.bin"), randomBytes(t, 600))

	srv := startServer(t, testConfig(root))
	got, _, err := newClient(t, srv.Addr()).download("openwrt.bin", modeOctet, nil)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("the deeper file was served instead of the shallow one")
	}
}

func TestRecursiveLookupRespectsDepthLimit(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a", "b", "c", "deep.bin"), []byte("deep"))

	cfg := testConfig(root)
	cfg.MaxLookupDepth = 2
	srv := startServer(t, cfg)
	_, _, err := newClient(t, srv.Addr()).download("deep.bin", modeOctet, nil)
	var peer *remoteError
	if !errors.As(err, &peer) || peer.Code != errFileNotFound {
		t.Fatalf("error = %v, want file not found", err)
	}
}

func TestRecursiveLookupCanBeDisabled(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "builds", "openwrt.bin"), []byte("image"))

	cfg := testConfig(root)
	cfg.RecursiveLookup = boolPtr(false)
	srv := startServer(t, cfg)
	_, _, err := newClient(t, srv.Addr()).download("openwrt.bin", modeOctet, nil)
	var peer *remoteError
	if !errors.As(err, &peer) || peer.Code != errFileNotFound {
		t.Fatalf("error = %v, want file not found", err)
	}
	if _, _, err := newClient(t, srv.Addr()).download("builds/openwrt.bin", modeOctet, nil); err != nil {
		t.Fatalf("exact path download: %v", err)
	}
}

func TestUploadsGoToUploadDirAndBecomeSearchable(t *testing.T) {
	root := t.TempDir()
	cfg := testConfig(root)
	cfg.Writable = true
	cfg.UploadDir = "uploads"
	srv := startServer(t, cfg)

	want := randomBytes(t, 3000)
	if _, err := newClient(t, srv.Addr()).upload("nand-dump.bin", modeOctet, want, nil); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "uploads", "nand-dump.bin")); err != nil {
		t.Fatalf("upload did not land in the upload directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "nand-dump.bin")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("upload also appeared in the served root")
	}

	// The upload directory is part of the search path, so the device can read
	// back what it just wrote.
	got, _, err := newClient(t, srv.Addr()).download("nand-dump.bin", modeOctet, nil)
	if err != nil {
		t.Fatalf("download of the uploaded file: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("read back %d bytes, want %d", len(got), len(want))
	}
}

func TestUploadCannotEscapeIntoSearchDir(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	images := filepath.Join(base, "images")
	writeFile(t, filepath.Join(images, "keep.bin"), []byte("keep"))
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := testConfig(root)
	cfg.Writable = true
	cfg.AllowOverwrite = true
	cfg.UploadDir = "uploads"
	cfg.SearchDirs = []string{images}
	srv := startServer(t, cfg)

	if _, err := newClient(t, srv.Addr()).upload("keep.bin", modeOctet, []byte("replaced"), nil); err != nil {
		t.Fatalf("upload: %v", err)
	}
	original, err := os.ReadFile(filepath.Join(images, "keep.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if string(original) != "keep" {
		t.Fatal("an upload overwrote a file in a read search directory")
	}
	if _, err := os.Stat(filepath.Join(root, "uploads", "keep.bin")); err != nil {
		t.Fatalf("upload missing from the upload directory: %v", err)
	}
}

func TestSearchDirsAreServed(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	extra := filepath.Join(base, "openwrt", "bin", "targets")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	want := randomBytes(t, 1200)
	writeFile(t, filepath.Join(extra, "airoha", "en7523", "sysupgrade.bin"), want)

	cfg := testConfig(root)
	cfg.SearchDirs = []string{extra}
	srv := startServer(t, cfg)

	got, _, err := newClient(t, srv.Addr()).download("sysupgrade.bin", modeOctet, nil)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("downloaded %d bytes, want %d", len(got), len(want))
	}
	if _, err := srv.Find("en7523/sysupgrade.bin"); err != nil {
		t.Fatalf("Find: %v", err)
	}
}

func TestPinEngineReadAndWrite(t *testing.T) {
	root := t.TempDir()
	want := randomBytes(t, 40000)
	writeFile(t, filepath.Join(root, "builds", "openwrt.bin"), want)

	cfg := testConfig(root)
	cfg.Engine = "pin"
	cfg.Writable = true
	cfg.UploadDir = "uploads"
	cfg.Timeout = config.Duration{Duration: 2 * time.Second}
	srv := startServer(t, cfg)

	// Recursive lookup and the upload directory behave the same on this engine.
	got, _, err := newClient(t, srv.Addr()).download("openwrt.bin", modeOctet, []option{
		{Name: "blksize", Value: "1024"},
		{Name: "tsize", Value: "0"},
	})
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("downloaded %d bytes, want %d", len(got), len(want))
	}

	dump := randomBytes(t, 5000)
	if _, err := newClient(t, srv.Addr()).upload("dump.bin", modeOctet, dump, nil); err != nil {
		t.Fatalf("upload: %v", err)
	}
	stored, err := os.ReadFile(filepath.Join(root, "uploads", "dump.bin"))
	if err != nil {
		t.Fatalf("uploaded file: %v", err)
	}
	if !bytes.Equal(stored, dump) {
		t.Fatalf("stored %d bytes, want %d", len(stored), len(dump))
	}
}

func TestPinEngineRejectsWriteWhenReadOnly(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "image.bin"), []byte("image"))
	cfg := testConfig(root)
	cfg.Engine = "pin"
	cfg.Timeout = config.Duration{Duration: time.Second}
	srv := startServer(t, cfg)

	if _, err := newClient(t, srv.Addr()).upload("dump.bin", modeOctet, []byte("data"), nil); err == nil {
		t.Fatal("write request was accepted by a read-only server")
	}
}

func TestUnknownEngineIsRejected(t *testing.T) {
	cfg := testConfig(t.TempDir())
	cfg.Engine = "bogus"
	if _, err := New(cfg); err == nil {
		t.Fatal("expected an error for an unknown engine")
	}
}
