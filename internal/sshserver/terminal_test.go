package sshserver

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestLineReaderAcceptsPTYCarriageReturn(t *testing.T) {
	var output bytes.Buffer
	r := newLineReader(bufio.NewReader(bytes.NewBufferString("status\r")), &output, true)
	line, err := r.ReadLine()
	if err != nil {
		t.Fatal(err)
	}
	if line != "status" {
		t.Fatalf("line = %q, want status", line)
	}
	if output.String() != "status\r\n" {
		t.Fatalf("echo = %q", output.String())
	}
}

func TestLineReaderAcceptsLFWithoutEcho(t *testing.T) {
	var output bytes.Buffer
	r := newLineReader(bufio.NewReader(bytes.NewBufferString("help\n")), &output, false)
	line, err := r.ReadLine()
	if err != nil {
		t.Fatal(err)
	}
	if line != "help" {
		t.Fatalf("line = %q, want help", line)
	}
	if output.Len() != 0 {
		t.Fatalf("unexpected echo %q", output.String())
	}
}

func TestLineReaderConsumesCRLFAsOneTerminator(t *testing.T) {
	var output bytes.Buffer
	r := newLineReader(bufio.NewReader(bytes.NewBufferString("list\r\ntail en7523\r\n")), &output, true)

	first, err := r.ReadLine()
	if err != nil || first != "list" {
		t.Fatalf("first = %q, err=%v", first, err)
	}
	second, err := r.ReadLine()
	if err != nil || second != "tail en7523" {
		t.Fatalf("second = %q, err=%v", second, err)
	}
}

func TestLineReaderEditing(t *testing.T) {
	var output bytes.Buffer
	input := []byte("statuz")
	input = append(input, 0x7f)
	input = append(input, 's', '\r')
	r := newLineReader(bufio.NewReader(bytes.NewReader(input)), &output, true)
	line, err := r.ReadLine()
	if err != nil {
		t.Fatal(err)
	}
	if line != "status" {
		t.Fatalf("line = %q, want status", line)
	}
}

func TestLineReaderInterruptAndEOF(t *testing.T) {
	r := newLineReader(bufio.NewReader(bytes.NewReader([]byte{0x03, 0x04})), io.Discard, true)
	if _, err := r.ReadLine(); !errors.Is(err, errLineInterrupted) {
		t.Fatalf("interrupt err = %v", err)
	}
	if _, err := r.ReadLine(); !errors.Is(err, io.EOF) {
		t.Fatalf("EOF err = %v", err)
	}
}

func TestLineReaderTabCompletion(t *testing.T) {
	var output bytes.Buffer
	r := newLineReader(bufio.NewReader(bytes.NewBufferString("sta\t\r")), &output, true)
	r.SetCompleter(func(line string) completionResult {
		if line == "sta" {
			return completionResult{Line: "status ", Candidates: []string{"status"}}
		}
		return completionResult{}
	})

	line, err := r.ReadLinePrompt("en7523> ")
	if err != nil {
		t.Fatal(err)
	}
	if line != "status " {
		t.Fatalf("line = %q, want status with trailing space", line)
	}
	if !strings.Contains(output.String(), "\r\x1b[2Ken7523> status ") {
		t.Fatalf("completion did not redraw prompt: %q", output.String())
	}
}

func TestLineReaderHistoryNavigation(t *testing.T) {
	var output bytes.Buffer
	input := bytes.NewBufferString("status\r\x1b[A\r")
	r := newLineReader(bufio.NewReader(input), &output, true)

	first, err := r.ReadLinePrompt("en7523> ")
	if err != nil {
		t.Fatal(err)
	}
	second, err := r.ReadLinePrompt("en7523> ")
	if err != nil {
		t.Fatal(err)
	}
	if first != "status" || second != "status" {
		t.Fatalf("history = first %q second %q, want status/status", first, second)
	}
}

func TestParseFollowTailArgs(t *testing.T) {
	cases := []struct {
		args       []string
		wantFollow bool
		wantTail   string
		wantOK     bool
	}{
		{nil, false, "", true},
		{[]string{"-f"}, true, "", true},
		{[]string{"--follow", "1024"}, true, "1024", true},
		{[]string{"1024", "-f"}, true, "1024", true},
		{[]string{"1024"}, false, "1024", true},
		{[]string{"1024", "2048"}, false, "", false},
		{[]string{"-f", "--follow"}, false, "", false},
	}
	for _, tc := range cases {
		gotFollow, gotTail, gotOK := parseFollowTailArgs(tc.args)
		if gotFollow != tc.wantFollow || gotTail != tc.wantTail || gotOK != tc.wantOK {
			t.Fatalf("parseFollowTailArgs(%v) = follow=%v tail=%q ok=%v, want follow=%v tail=%q ok=%v",
				tc.args, gotFollow, gotTail, gotOK, tc.wantFollow, tc.wantTail, tc.wantOK)
		}
	}
}

func TestLineReaderCyclesCompletionsWithRepeatedTab(t *testing.T) {
	var output bytes.Buffer
	input := bytes.NewBufferString("x\t\t\t\r")
	r := newLineReader(bufio.NewReader(input), &output, true)
	r.SetCompleter(func(line string) completionResult {
		if line != "x" {
			return completionResult{}
		}
		return completionResult{
			Line:         "xmodem-",
			Candidates:   []string{"xmodem-receive", "xmodem-send"},
			ReplaceStart: 0,
			ReplaceEnd:   1,
			AppendSpace:  true,
		}
	})

	line, err := r.ReadLinePrompt("en7523> ")
	if err != nil {
		t.Fatal(err)
	}
	if line != "xmodem-send " {
		t.Fatalf("line = %q, want cycled xmodem-send", line)
	}
	if !strings.Contains(output.String(), "xmodem-receive") || !strings.Contains(output.String(), "xmodem-send") {
		t.Fatalf("candidate list not shown: %q", output.String())
	}
}

func TestLineReaderShiftTabCyclesBackwards(t *testing.T) {
	var output bytes.Buffer
	input := bytes.NewBufferString("x\t\x1b[Z\r")
	r := newLineReader(bufio.NewReader(input), &output, true)
	r.SetCompleter(func(line string) completionResult {
		if line != "x" {
			return completionResult{}
		}
		return completionResult{
			Line:         "xmodem-",
			Candidates:   []string{"xmodem-receive", "xmodem-send"},
			ReplaceStart: 0,
			ReplaceEnd:   1,
			AppendSpace:  true,
		}
	})

	line, err := r.ReadLinePrompt("en7523> ")
	if err != nil {
		t.Fatal(err)
	}
	if line != "xmodem-send " {
		t.Fatalf("line = %q, want reverse-cycled xmodem-send", line)
	}
}
