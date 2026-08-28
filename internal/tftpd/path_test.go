package tftpd

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestResolvePathAcceptsNames(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "en7523"), 0o755); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, want string }{
		{"image.bin", filepath.Join(root, "image.bin")},
		{"/image.bin", filepath.Join(root, "image.bin")},
		{"en7523/image.bin", filepath.Join(root, "en7523", "image.bin")},
		{"./en7523/image.bin", filepath.Join(root, "en7523", "image.bin")},
		{"en7523//image.bin", filepath.Join(root, "en7523", "image.bin")},
		{`en7523\image.bin`, filepath.Join(root, "en7523", "image.bin")},
	} {
		got, err := resolvePath(root, tc.name)
		if err != nil {
			t.Fatalf("resolvePath(%q): %v", tc.name, err)
		}
		if got != tc.want {
			t.Fatalf("resolvePath(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestResolvePathRejectsTraversal(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{
		"../secret",
		"../../etc/passwd",
		"/../secret",
		"en7523/../../secret",
		`..\secret`,
		"",
		"/",
		"bad\x01name",
	} {
		if got, err := resolvePath(root, name); err == nil {
			t.Fatalf("resolvePath(%q) = %q, want an error", name, got)
		}
	}
}

func TestResolvePathRejectsSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	for _, dir := range []string{root, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.bin"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}

	if _, err := resolvePath(root, "escape/secret.bin"); err == nil {
		t.Fatal("expected the symlinked path to be rejected")
	}
	if _, err := resolvePath(root, "escape/new.bin"); err == nil {
		t.Fatal("expected a new file below the symlink to be rejected")
	}
}

func TestNetasciiEncode(t *testing.T) {
	got := encodeNetascii(nil, []byte("a\nb\rc"))
	want := []byte("a\r\nb\r\x00c")
	if !bytes.Equal(got, want) {
		t.Fatalf("encodeNetascii = %q, want %q", got, want)
	}
}

func TestNetasciiRoundTrip(t *testing.T) {
	source := []byte("line one\nline two\rcarriage\n\nend")
	encoded := encodeNetascii(nil, source)

	var out bytes.Buffer
	writer := newNetasciiWriter(&out)
	// Write in small chunks so the CR state machine crosses buffer boundaries.
	for i := 0; i < len(encoded); i += 3 {
		end := min(i+3, len(encoded))
		if _, err := writer.Write(encoded[i:end]); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	if err := writer.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if !bytes.Equal(out.Bytes(), source) {
		t.Fatalf("round trip = %q, want %q", out.Bytes(), source)
	}
}

func TestNetasciiReader(t *testing.T) {
	reader := newNetasciiReader(bytes.NewReader([]byte("a\nb")))
	got, err := readAll(reader)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if want := []byte("a\r\nb"); !bytes.Equal(got, want) {
		t.Fatalf("netasciiReader = %q, want %q", got, want)
	}
}

func readAll(r io.Reader) ([]byte, error) {
	var out []byte
	buf := make([]byte, 3)
	for {
		n, err := r.Read(buf)
		out = append(out, buf[:n]...)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
	}
}
