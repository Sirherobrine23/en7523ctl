package seriald

import "testing"

func TestByteRing(t *testing.T) {
	r := NewByteRing(5)
	_, _ = r.Write([]byte("abcdef"))
	if got := string(r.Bytes()); got != "bcdef" {
		t.Fatalf("got %q", got)
	}
	if got := string(r.Tail(3)); got != "def" {
		t.Fatalf("tail %q", got)
	}
}

func TestByteRingCursorReadSince(t *testing.T) {
	r := NewByteRing(5)
	if _, err := r.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if got := r.Cursor(); got != 3 {
		t.Fatalf("cursor=%d want=3", got)
	}
	data, next, truncated := r.ReadSince(1, 10)
	if string(data) != "bc" || next != 3 || truncated {
		t.Fatalf("ReadSince(1) data=%q next=%d truncated=%v", data, next, truncated)
	}

	if _, err := r.Write([]byte("defg")); err != nil {
		t.Fatal(err)
	}
	// Total is now 7 and the five retained bytes are cdefg (oldest cursor 2).
	data, next, truncated = r.ReadSince(0, 3)
	if string(data) != "cde" || next != 5 || !truncated {
		t.Fatalf("overflow read data=%q next=%d truncated=%v", data, next, truncated)
	}
	data, next, truncated = r.ReadSince(next, 10)
	if string(data) != "fg" || next != 7 || truncated {
		t.Fatalf("continuation data=%q next=%d truncated=%v", data, next, truncated)
	}
}

func TestByteRingReadSinceFutureCursorClampsToCurrent(t *testing.T) {
	r := NewByteRing(8)
	_, _ = r.Write([]byte("abc"))
	data, next, truncated := r.ReadSince(99, 8)
	if len(data) != 0 || next != 3 || truncated {
		t.Fatalf("data=%q next=%d truncated=%v", data, next, truncated)
	}
}
