package seriald

import "sync"

type ByteRing struct {
	mu   sync.RWMutex
	buf  []byte
	pos  int
	full bool
}

func NewByteRing(size int) *ByteRing {
	if size < 1 {
		size = 1
	}
	return &ByteRing{buf: make([]byte, size)}
}

func (r *ByteRing) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range p {
		r.buf[r.pos] = b
		r.pos = (r.pos + 1) % len(r.buf)
		if r.pos == 0 {
			r.full = true
		}
	}
	return len(p), nil
}

func (r *ByteRing) Bytes() []byte {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if !r.full {
		return append([]byte(nil), r.buf[:r.pos]...)
	}
	out := make([]byte, 0, len(r.buf))
	out = append(out, r.buf[r.pos:]...)
	out = append(out, r.buf[:r.pos]...)
	return out
}

func (r *ByteRing) Tail(n int) []byte {
	b := r.Bytes()
	if n <= 0 || n >= len(b) {
		return b
	}
	return append([]byte(nil), b[len(b)-n:]...)
}
