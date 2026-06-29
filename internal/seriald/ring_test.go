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
