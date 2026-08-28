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

	pin "github.com/pin/tftp/v3"
)

// servePin runs the transfers with github.com/pin/tftp instead of the built-in
// protocol engine. File lookup, the upload directory, the size limit and the
// transfer bookkeeping are the same for both engines: only the packet handling
// differs. It is worth choosing when single-port mode (strict firewalls) or
// the anticipate window (much faster downloads over slow links) is needed.
func (s *Server) servePin(ctx context.Context) error {
	writeHandler := s.pinWriteHandler
	if !s.cfg.Writable {
		// A nil handler makes the library reject write requests.
		writeHandler = nil
	}
	server := pin.NewServer(s.pinReadHandler, writeHandler)
	server.SetTimeout(s.cfg.Timeout.Duration)
	server.SetRetries(s.cfg.Retries)
	if s.cfg.BlockSize >= defaultBlockSize {
		server.SetBlockSize(s.cfg.BlockSize)
	}
	if s.cfg.SinglePort {
		server.EnableSinglePort()
	}
	if s.cfg.Anticipate > 1 {
		server.SetAnticipate(uint(s.cfg.Anticipate))
	}

	stopped := make(chan struct{})
	go func() {
		<-ctx.Done()
		server.Shutdown()
		close(stopped)
	}()

	err := server.Serve(s.conn)
	if ctx.Err() != nil {
		<-stopped
		return nil
	}
	return err
}

func (s *Server) pinReadHandler(filename string, rf io.ReaderFrom) error {
	client := pinRemote(rf)
	path, err := s.files.ResolveRead(filename)
	if err != nil {
		log.Printf("tftp op=read client=%s file=%q failed error=%q", client, filename, err)
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		log.Printf("tftp op=read client=%s file=%q failed error=%q", client, filename, err)
		return err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", s.RelativePath(path))
	}
	if outgoing, ok := rf.(pin.OutgoingTransfer); ok {
		outgoing.SetSize(info.Size())
	}

	id := s.beginTransfer("read", client, filename, "", path, s.cfg.BlockSize, info.Size())
	started := time.Now()
	log.Printf("tftp op=read client=%s file=%q path=%q size=%d started", client, filename, s.RelativePath(path), info.Size())

	counter := &countingReader{reader: file, report: func(n int64) { s.updateTransfer(id, n, 0) }}
	sent, err := rf.ReadFrom(counter)
	s.finishTransfer(id, err)
	if err != nil {
		log.Printf("tftp op=read client=%s file=%q aborted error=%q", client, filename, err)
		return err
	}
	elapsed := time.Since(started)
	log.Printf("tftp op=read client=%s file=%q sent=%d duration=%s rate=%s",
		client, filename, sent, elapsed.Round(time.Millisecond), formatRate(sent, elapsed))
	return nil
}

func (s *Server) pinWriteHandler(filename string, wt io.WriterTo) error {
	client := pinRemote(wt)
	path, err := s.files.ResolveWrite(filename)
	if err != nil {
		log.Printf("tftp op=write client=%s file=%q failed error=%q", client, filename, err)
		return err
	}
	dir, _, err := s.prepareUpload(path)
	if err != nil {
		log.Printf("tftp op=write client=%s file=%q failed error=%q", client, filename, err)
		return err
	}

	var total int64
	if incoming, ok := wt.(pin.IncomingTransfer); ok {
		if size, known := incoming.Size(); known {
			total = size
		}
	}
	if s.cfg.MaxFileSize > 0 && total > s.cfg.MaxFileSize {
		err := fmt.Errorf("announced size %d exceeds max_file_size %d", total, s.cfg.MaxFileSize)
		log.Printf("tftp op=write client=%s file=%q failed error=%q", client, filename, err)
		return err
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tftp-*")
	if err != nil {
		return fmt.Errorf("create temporary file: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()

	id := s.beginTransfer("write", client, filename, "", path, s.cfg.BlockSize, total)
	started := time.Now()
	log.Printf("tftp op=write client=%s file=%q path=%q tsize=%d started", client, filename, s.RelativePath(path), total)

	buffered := bufio.NewWriterSize(tmp, 64*1024)
	counter := &countingWriter{
		writer: buffered,
		limit:  s.cfg.MaxFileSize,
		report: func(n int64) { s.updateTransfer(id, n, 0) },
	}
	received, err := wt.WriteTo(counter)
	if err != nil {
		s.finishTransfer(id, err)
		log.Printf("tftp op=write client=%s file=%q aborted error=%q", client, filename, err)
		return err
	}
	if err := commitUpload(tmp, buffered, nil, path); err != nil {
		s.finishTransfer(id, err)
		return fmt.Errorf("install %s: %w", s.RelativePath(path), err)
	}
	committed = true

	s.setTransferTotal(id, received)
	s.finishTransfer(id, nil)
	elapsed := time.Since(started)
	log.Printf("tftp op=write client=%s file=%q received=%d path=%q duration=%s rate=%s",
		client, filename, received, s.RelativePath(path), elapsed.Round(time.Millisecond), formatRate(received, elapsed))
	return nil
}

func pinRemote(transfer any) string {
	switch value := transfer.(type) {
	case pin.OutgoingTransfer:
		addr := value.RemoteAddr()
		return addr.String()
	case pin.IncomingTransfer:
		addr := value.RemoteAddr()
		return addr.String()
	}
	return "unknown"
}

// countingReader reports how many bytes the engine has pulled from the file.
type countingReader struct {
	reader io.Reader
	count  int64
	report func(int64)
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.reader.Read(p)
	if n > 0 {
		c.count += int64(n)
		if c.report != nil {
			c.report(c.count)
		}
	}
	return n, err
}

// countingWriter reports upload progress and enforces the size limit, since
// the library streams the payload straight into the destination writer.
type countingWriter struct {
	writer io.Writer
	count  int64
	limit  int64
	report func(int64)
}

var errUploadTooLarge = errors.New("upload exceeds max_file_size")

func (c *countingWriter) Write(p []byte) (int, error) {
	if c.limit > 0 && c.count+int64(len(p)) > c.limit {
		return 0, fmt.Errorf("%w %d", errUploadTooLarge, c.limit)
	}
	n, err := c.writer.Write(p)
	if n > 0 {
		c.count += int64(n)
		if c.report != nil {
			c.report(c.count)
		}
	}
	return n, err
}
