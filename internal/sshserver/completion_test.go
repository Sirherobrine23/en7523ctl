package sshserver

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSplitCommandLineQuotesAndEscapes(t *testing.T) {
	args, err := splitCommandLine(`xmodem-send uart0 "/tmp/my image.bin" 1k`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"xmodem-send", "uart0", "/tmp/my image.bin", "1k"}
	if !slices.Equal(args, want) {
		t.Fatalf("args = %#v, want %#v", args, want)
	}

	args, err = splitCommandLine(`ymodem-send uart0 /tmp/my\ image.bin remote.bin`)
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"ymodem-send", "uart0", "/tmp/my image.bin", "remote.bin"}
	if !slices.Equal(args, want) {
		t.Fatalf("escaped args = %#v, want %#v", args, want)
	}
}

func TestSplitCommandLineRejectsIncompleteInput(t *testing.T) {
	if _, err := splitCommandLine(`xmodem-send "unterminated`); err == nil {
		t.Fatal("unterminated quote was accepted")
	}
	if _, err := splitCommandLine(`xmodem-send file\`); err == nil {
		t.Fatal("unfinished escape was accepted")
	}
}

func TestPathCandidatesIncludeDirectoriesAndEscapeSpaces(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "alpha.bin"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "alpha two.bin"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "alpha-dir"), 0o755); err != nil {
		t.Fatal(err)
	}

	prefix := filepath.Join(dir, "alpha")
	candidates := pathCandidates(prefix, pathRegularFiles)
	wantDir := filepath.Join(dir, "alpha-dir") + string(filepath.Separator)
	wantFile := filepath.Join(dir, "alpha.bin")
	wantSpaced := filepath.Join(dir, "alpha two.bin")
	for _, want := range []string{wantDir, wantFile, wantSpaced} {
		if !slices.Contains(candidates, want) {
			t.Fatalf("candidate %q missing from %#v", want, candidates)
		}
	}

	ctx := newCompletionContext("xmodem-send " + prefix)
	result := completePathToken(ctx, pathRegularFiles)
	if !slices.Contains(result.Candidates, escapeCompletionValue(wantSpaced)) {
		t.Fatalf("escaped file candidate missing from %#v", result.Candidates)
	}
	if !strings.Contains(escapeCompletionValue(wantSpaced), `\ `) {
		t.Fatalf("space was not escaped: %q", escapeCompletionValue(wantSpaced))
	}
}

func TestCompleteConsoleLineCommandsAndXModemMode(t *testing.T) {
	result := completeConsoleLine("x")
	if len(result.Candidates) != 1 || result.Candidates[0] != "xmodem-send" {
		t.Fatalf("unexpected x* command completion %#v", result.Candidates)
	}
	if result.Line != "xmodem-send " {
		t.Fatalf("unexpected first completion line %q", result.Line)
	}

	result = completeConsoleLine("xmodem-send firmware.bin ")
	if !slices.Contains(result.Candidates, "1k") {
		t.Fatalf("1k mode missing from %#v", result.Candidates)
	}
}
