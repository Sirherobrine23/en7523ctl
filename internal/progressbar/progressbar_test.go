package progressbar

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestKnownProgressBar(t *testing.T) {
	var output bytes.Buffer
	bar := New(&output, "XMODEM send", 1024)
	bar.Update(512, 1024)
	bar.Finish()
	text := output.String()
	if !strings.Contains(text, "100%") || !strings.Contains(text, "1.0 KiB/1.0 KiB") || !strings.Contains(text, "ETA 00:00") {
		t.Fatalf("unexpected progress output: %q", text)
	}
}

func TestIndeterminateProgressBar(t *testing.T) {
	var output bytes.Buffer
	bar := New(&output, "XMODEM receive", 0)
	bar.Update(2048, 0)
	bar.Finish()
	if text := output.String(); !strings.Contains(text, "2.0 KiB") || !strings.Contains(text, "ETA --:--") {
		t.Fatalf("unexpected progress output: %q", text)
	}
}

func TestKnownProgressBarETA(t *testing.T) {
	bar := &Bar{
		label:   "YMODEM send",
		width:   defaultWidth,
		start:   time.Unix(100, 0),
		current: 512,
		total:   1024,
	}
	frame := bar.frameLocked(time.Unix(102, 0))
	if !strings.Contains(frame, "ETA 00:02") {
		t.Fatalf("unexpected ETA: %q", frame)
	}
}

func TestFormatETA(t *testing.T) {
	tests := []struct {
		name      string
		remaining time.Duration
		known     bool
		want      string
	}{
		{name: "unknown", known: false, want: "--:--"},
		{name: "complete", known: true, want: "00:00"},
		{name: "round up", remaining: time.Millisecond, known: true, want: "00:01"},
		{name: "minutes", remaining: 65 * time.Second, known: true, want: "01:05"},
		{name: "hours", remaining: 65 * time.Minute, known: true, want: "01:05:00"},
		{name: "days", remaining: 25 * time.Hour, known: true, want: "1d 01:00:00"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := formatETA(test.remaining, test.known); got != test.want {
				t.Fatalf("formatETA(%s, %v) = %q, want %q", test.remaining, test.known, got, test.want)
			}
		})
	}
}
