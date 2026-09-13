package seriald

import "sync"

type ByteRing struct {
	mu    sync.RWMutex
	buf   []byte
	pos   int
	full  bool
	total uint64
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
		r.total++
	}
	return len(p), nil
}

func (r *ByteRing) bytesLocked() []byte {
	if !r.full {
		return append([]byte(nil), r.buf[:r.pos]...)
	}
	out := make([]byte, 0, len(r.buf))
	out = append(out, r.buf[r.pos:]...)
	out = append(out, r.buf[:r.pos]...)
	return out
}

func (r *ByteRing) Bytes() []byte {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.bytesLocked()
}

func (r *ByteRing) Tail(n int) []byte {
	r.mu.RLock()
	defer r.mu.RUnlock()
	b := r.bytesLocked()
	if n <= 0 || n >= len(b) {
		return b
	}
	return append([]byte(nil), b[len(b)-n:]...)
}

// Cursor returns the absolute byte offset immediately after the newest byte in
// the ring. It is monotonic for the lifetime of the daemon and is intended for
// consumers that need incremental reads without replaying old UART output.
func (r *ByteRing) Cursor() uint64 {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.total
}

// ReadSince returns bytes starting at the absolute cursor. next is the cursor
// immediately after the returned data. truncated is true when cursor pointed
// to data that had already fallen out of the ring and the read therefore had
// to start at the oldest byte still retained.
func (r *ByteRing) ReadSince(cursor uint64, max int) (data []byte, next uint64, truncated bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	available := r.pos
	if r.full {
		available = len(r.buf)
	}
	oldest := r.total - uint64(available)
	if cursor < oldest {
		cursor = oldest
		truncated = true
	}
	if cursor > r.total {
		cursor = r.total
	}
	if cursor == r.total || available == 0 {
		return nil, cursor, truncated
	}

	all := r.bytesLocked()
	start := int(cursor - oldest)
	end := len(all)
	if max > 0 && start+max < end {
		end = start + max
	}
	out := append([]byte(nil), all[start:end]...)
	return out, cursor + uint64(len(out)), truncated
}
