package webserver

import (
	"context"
	"testing"
	"time"
)

func TestWatchMatcherContainsAcrossChunks(t *testing.T) {
	m, err := newWatchMatcher("U-Boot>", "contains", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Feed([]byte("noise U-Bo")); ok {
		t.Fatal("matched too early")
	}
	got, ok := m.Feed([]byte("ot> "))
	if !ok || got != "U-Boot>" {
		t.Fatalf("got=%q ok=%v", got, ok)
	}
}

func TestWatchMatcherExactLine(t *testing.T) {
	m, err := newWatchMatcher("CCCCC", "exact_line", true)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := m.Feed([]byte("boot\r\nCCCCC\r\n"))
	if !ok || got != "CCCCC" {
		t.Fatalf("got=%q ok=%v", got, ok)
	}
}

func TestWatchMatcherRegexCaseInsensitive(t *testing.T) {
	m, err := newWatchMatcher(`press\s+x`, "regex", false)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := m.Feed([]byte("PRESS   X to continue"))
	if !ok || got != "PRESS   X" {
		t.Fatalf("got=%q ok=%v", got, ok)
	}
}

func TestWatchManagerPollFiltersOwner(t *testing.T) {
	m := newWatchManager()
	m.publish(serialWatchEvent{WatchID: "watch-1", Port: "uart0", Pattern: "A", Matched: "A", Notify: true, owner: "client-a"})
	m.publish(serialWatchEvent{WatchID: "watch-2", Port: "uart0", Pattern: "B", Matched: "B", Notify: true, owner: "client-b"})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	events, next, err := m.poll(ctx, "client-a", "", 0, 16, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].WatchID != "watch-1" {
		t.Fatalf("events=%+v", events)
	}
	if next != 2 {
		t.Fatalf("next=%d want=2", next)
	}
}
