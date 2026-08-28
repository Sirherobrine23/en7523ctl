package tftpd

import "io"

// netasciiReader converts local line endings into netascii while the file is
// streamed to the client: LF becomes CR LF and a lone CR becomes CR NUL.
type netasciiReader struct {
	src  io.Reader
	in   []byte
	out  []byte
	off  int
	last error
}

func newNetasciiReader(src io.Reader) *netasciiReader {
	return &netasciiReader{src: src, in: make([]byte, 4096)}
}

func (r *netasciiReader) Read(p []byte) (int, error) {
	for r.off >= len(r.out) {
		if r.last != nil {
			return 0, r.last
		}
		n, err := r.src.Read(r.in)
		if n > 0 {
			r.out = encodeNetascii(r.out[:0], r.in[:n])
			r.off = 0
		}
		if err != nil {
			r.last = err
			if n == 0 {
				return 0, err
			}
		}
	}
	n := copy(p, r.out[r.off:])
	r.off += n
	return n, nil
}

func encodeNetascii(dst, src []byte) []byte {
	for _, b := range src {
		switch b {
		case '\n':
			dst = append(dst, '\r', '\n')
		case '\r':
			dst = append(dst, '\r', 0)
		default:
			dst = append(dst, b)
		}
	}
	return dst
}

// netasciiWriter converts a received netascii stream back to local line
// endings: CR LF becomes LF and CR NUL becomes CR.
type netasciiWriter struct {
	dst        io.Writer
	pendingCR  bool
	buf        []byte
	writtenLen int64
}

func newNetasciiWriter(dst io.Writer) *netasciiWriter {
	return &netasciiWriter{dst: dst}
}

func (w *netasciiWriter) Write(p []byte) (int, error) {
	w.buf = w.buf[:0]
	for _, b := range p {
		if w.pendingCR {
			w.pendingCR = false
			switch b {
			case '\n':
				w.buf = append(w.buf, '\n')
			case 0:
				w.buf = append(w.buf, '\r')
			default:
				w.buf = append(w.buf, '\r')
				if b == '\r' {
					w.pendingCR = true
					continue
				}
				w.buf = append(w.buf, b)
			}
			continue
		}
		if b == '\r' {
			w.pendingCR = true
			continue
		}
		w.buf = append(w.buf, b)
	}
	if len(w.buf) > 0 {
		n, err := w.dst.Write(w.buf)
		w.writtenLen += int64(n)
		if err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// Flush writes a trailing carriage return that had no continuation byte.
func (w *netasciiWriter) Flush() error {
	if !w.pendingCR {
		return nil
	}
	w.pendingCR = false
	n, err := w.dst.Write([]byte{'\r'})
	w.writtenLen += int64(n)
	return err
}
