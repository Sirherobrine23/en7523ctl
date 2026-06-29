package sshserver

import (
	"bufio"
	"bytes"
	"errors"
	"io"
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
