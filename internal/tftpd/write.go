package tftpd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"
)

// handleWrite answers a write request. Data is staged in a temporary file next
// to the destination and renamed once the last block arrives, so an aborted
// upload never leaves a half-written image in place.
func (s *Server) handleWrite(ctx context.Context, t *transfer, req *request) {
	if !s.cfg.Writable {
		t.fail("write", req, errAccessViolation, errors.New("tftp server is read-only"))
		return
	}
	// Uploads never land in the served root unless it is also the upload
	// directory: tftp.upload_dir keeps device dumps apart from boot images.
	path, err := s.files.ResolveWrite(req.Filename)
	if err != nil {
		t.fail("write", req, errAccessViolation, err)
		return
	}

	dir, code, err := s.prepareUpload(path)
	if err != nil {
		t.fail("write", req, code, err)
		return
	}

	neg, err := s.negotiate(req, 0, false)
	if err != nil {
		t.fail("write", req, errOptionNegotiation, err)
		return
	}
	if neg.hasTsize && s.cfg.MaxFileSize > 0 && neg.tsize > s.cfg.MaxFileSize {
		t.fail("write", req, errDiskFull, fmt.Errorf("announced size %d exceeds max_file_size %d", neg.tsize, s.cfg.MaxFileSize))
		return
	}
	t.timeout = neg.timeout
	t.rx = make([]byte, neg.blockSize+headerSize)

	total := int64(0)
	if neg.hasTsize {
		total = neg.tsize
	}
	t.id = s.beginTransfer("write", t.remote.String(), req.Filename, req.Mode, path, neg.blockSize, total)

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tftp-*")
	if err != nil {
		t.fail("write", req, errNotDefined, fmt.Errorf("create temporary file: %w", err))
		return
	}
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()

	buffered := bufio.NewWriterSize(tmp, 64*1024)
	var writer io.Writer = buffered
	var netascii *netasciiWriter
	if req.Mode == modeNetascii {
		netascii = newNetasciiWriter(buffered)
		writer = netascii
	}

	started := time.Now()
	log.Printf("tftp op=write client=%s file=%q path=%q mode=%s blksize=%d tsize=%d started",
		t.remote, req.Filename, s.RelativePath(path), req.Mode, neg.blockSize, total)

	reply := encodeAck(0)
	if len(neg.accepted) > 0 {
		reply = encodeOACK(neg.accepted)
	}

	var received int64
	var payload []byte
	expected := uint16(1)
	for {
		want := expected
		payload = payload[:0]
		err := t.exchange(ctx, reply, func(pkt []byte) (bool, error) {
			block, data, ok := parseData(pkt)
			if !ok {
				return false, nil
			}
			if block == want {
				payload = append(payload, data...)
				return true, nil
			}
			if block == want-1 {
				// The client missed the acknowledgement of the previous block.
				_ = t.conn.SetWriteDeadline(time.Now().Add(time.Second))
				_, _ = t.conn.Write(encodeAck(block))
			}
			return false, nil
		})
		if err != nil {
			t.abort("write", req, fmt.Errorf("block %d: %w", want, err))
			return
		}

		if s.cfg.MaxFileSize > 0 && received+int64(len(payload)) > s.cfg.MaxFileSize {
			t.fail("write", req, errDiskFull, fmt.Errorf("upload exceeds max_file_size %d", s.cfg.MaxFileSize))
			return
		}
		if _, err := writer.Write(payload); err != nil {
			t.fail("write", req, errDiskFull, fmt.Errorf("write %s: %w", s.RelativePath(path), err))
			return
		}
		received += int64(len(payload))
		s.updateTransfer(t.id, received, neg.blockSize)

		reply = encodeAck(want)
		if len(payload) < neg.blockSize {
			break
		}
		expected++
	}

	if err := commitUpload(tmp, buffered, netascii, path); err != nil {
		t.fail("write", req, errDiskFull, fmt.Errorf("install %s: %w", s.RelativePath(path), err))
		return
	}
	committed = true

	// The final acknowledgement is sent once and repeated while the client
	// retransmits the last block, as described by the dallying rule of
	// RFC 1350.
	_ = t.conn.SetWriteDeadline(time.Now().Add(time.Second))
	_, _ = t.conn.Write(reply)

	s.setTransferTotal(t.id, received)
	s.finishTransfer(t.id, nil)
	elapsed := time.Since(started)
	log.Printf("tftp op=write client=%s file=%q received=%d path=%q duration=%s rate=%s",
		t.remote, req.Filename, received, s.RelativePath(path), elapsed.Round(time.Millisecond), formatRate(received, elapsed))

	t.dally(ctx, reply, expected)
}

// dally re-acknowledges retransmissions of the final block for one timeout
// window so a client that lost the last ACK does not report a failure.
func (t *transfer) dally(ctx context.Context, ack []byte, lastBlock uint16) {
	deadline := time.Now().Add(t.timeout)
	for {
		if ctx.Err() != nil {
			return
		}
		if err := t.conn.SetReadDeadline(deadline); err != nil {
			return
		}
		n, err := t.conn.Read(t.rx)
		if err != nil {
			return
		}
		if block, _, ok := parseData(t.rx[:n]); ok && block == lastBlock {
			_ = t.conn.SetWriteDeadline(time.Now().Add(time.Second))
			_, _ = t.conn.Write(ack)
		}
	}
}

// prepareUpload validates the destination of an upload and returns the
// directory that will hold the staging file. The returned code is the TFTP
// error the client should receive when err is not nil.
func (s *Server) prepareUpload(path string) (string, uint16, error) {
	dir := filepath.Dir(path)
	switch info, err := os.Stat(dir); {
	case err == nil && !info.IsDir():
		return "", errAccessViolation, fmt.Errorf("%s is not a directory", s.RelativePath(dir))
	case errors.Is(err, os.ErrNotExist) && s.cfg.CreateDirs:
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", errNotDefined, fmt.Errorf("create %s: %w", s.RelativePath(dir), err)
		}
	case errors.Is(err, os.ErrNotExist):
		return "", errFileNotFound, fmt.Errorf("directory %s does not exist", s.RelativePath(dir))
	case err != nil:
		return "", errNotDefined, err
	}

	if info, err := os.Stat(path); err == nil {
		if info.IsDir() {
			return "", errAccessViolation, fmt.Errorf("%s is a directory", s.RelativePath(path))
		}
		if !s.cfg.AllowOverwrite {
			return "", errFileExists, fmt.Errorf("%s already exists", s.RelativePath(path))
		}
	}
	return dir, 0, nil
}

// commitUpload flushes the staging file and installs it at its final path.
func commitUpload(tmp *os.File, buffered *bufio.Writer, netascii *netasciiWriter, path string) error {
	if netascii != nil {
		if err := netascii.Flush(); err != nil {
			return err
		}
	}
	if buffered != nil {
		if err := buffered.Flush(); err != nil {
			return err
		}
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
