package tftpd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"time"
)

// handleRead answers a read request by streaming a file from the served root
// to the client, one DATA block per acknowledgement.
func (s *Server) handleRead(ctx context.Context, t *transfer, req *request) {
	path, err := s.files.ResolveRead(req.Filename)
	if err != nil {
		t.fail("read", req, readErrorCode(err), err)
		return
	}
	file, err := os.Open(path)
	if err != nil {
		code := errAccessViolation
		if errors.Is(err, os.ErrNotExist) {
			code = errFileNotFound
		}
		t.fail("read", req, code, fmt.Errorf("open %s: %w", s.RelativePath(path), err))
		return
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		t.fail("read", req, errNotDefined, err)
		return
	}
	if !info.Mode().IsRegular() {
		t.fail("read", req, errAccessViolation, fmt.Errorf("%s is not a regular file", s.RelativePath(path)))
		return
	}

	neg, err := s.negotiate(req, info.Size(), true)
	if err != nil {
		t.fail("read", req, errOptionNegotiation, err)
		return
	}
	t.timeout = neg.timeout
	t.rx = make([]byte, neg.blockSize+headerSize)
	t.id = s.beginTransfer("read", t.remote.String(), req.Filename, req.Mode, path, neg.blockSize, info.Size())

	started := time.Now()
	log.Printf("tftp op=read client=%s file=%q path=%q mode=%s blksize=%d size=%d started",
		t.remote, req.Filename, s.RelativePath(path), req.Mode, neg.blockSize, info.Size())

	if len(neg.accepted) > 0 {
		err := t.exchange(ctx, encodeOACK(neg.accepted), func(pkt []byte) (bool, error) {
			block, ok := parseAck(pkt)
			return ok && block == 0, nil
		})
		if err != nil {
			t.abort("read", req, fmt.Errorf("option acknowledgement: %w", err))
			return
		}
	}

	var reader io.Reader = bufio.NewReaderSize(file, 64*1024)
	if req.Mode == modeNetascii {
		reader = newNetasciiReader(reader)
	}

	buf := make([]byte, neg.blockSize)
	var sent int64
	var block uint16
	for {
		n, err := io.ReadFull(reader, buf)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.fail("read", req, errNotDefined, fmt.Errorf("read %s: %w", s.RelativePath(path), err))
			return
		}
		block++
		expected := block
		if err := t.exchange(ctx, encodeData(block, buf[:n]), func(pkt []byte) (bool, error) {
			ack, ok := parseAck(pkt)
			return ok && ack == expected, nil
		}); err != nil {
			t.abort("read", req, fmt.Errorf("block %d: %w", expected, err))
			return
		}
		sent += int64(n)
		s.updateTransfer(t.id, sent, neg.blockSize)
		// A short block, including an empty one, terminates the transfer.
		if n < neg.blockSize {
			break
		}
	}

	s.finishTransfer(t.id, nil)
	elapsed := time.Since(started)
	log.Printf("tftp op=read client=%s file=%q sent=%d duration=%s rate=%s",
		t.remote, req.Filename, sent, elapsed.Round(time.Millisecond), formatRate(sent, elapsed))
}

// readErrorCode maps a lookup failure to the TFTP error code a client expects.
func readErrorCode(err error) uint16 {
	if errors.Is(err, os.ErrNotExist) {
		return errFileNotFound
	}
	return errAccessViolation
}

func formatRate(bytes int64, elapsed time.Duration) string {
	if elapsed <= 0 || bytes <= 0 {
		return "0 B/s"
	}
	rate := float64(bytes) / elapsed.Seconds()
	switch {
	case rate >= 1<<20:
		return fmt.Sprintf("%.2f MiB/s", rate/(1<<20))
	case rate >= 1<<10:
		return fmt.Sprintf("%.2f KiB/s", rate/(1<<10))
	default:
		return fmt.Sprintf("%.0f B/s", rate)
	}
}
