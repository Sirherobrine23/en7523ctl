package seriald

import (
	"context"
	"errors"
	"testing"
)

func TestConsoleLeaseTakeover(t *testing.T) {
	port := &ManagedPort{}
	first, err := port.AcquireConsole(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()

	if !port.ConsoleActive() {
		t.Fatal("console should be active after the first lease")
	}
	if _, err := port.AcquireConsole(context.Background(), false); !errors.Is(err, ErrConsoleBusy) {
		t.Fatalf("second lease error = %v, want ErrConsoleBusy", err)
	}

	second, err := port.AcquireConsole(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Release()

	select {
	case <-first.Context().Done():
		if !errors.Is(context.Cause(first.Context()), ErrConsoleTakenOver) {
			t.Fatalf("first lease cause = %v, want ErrConsoleTakenOver", context.Cause(first.Context()))
		}
	default:
		t.Fatal("first lease was not canceled by takeover")
	}

	first.Release()
	if !port.ConsoleActive() {
		t.Fatal("releasing the replaced lease cleared the new lease")
	}
	second.Release()
	if port.ConsoleActive() {
		t.Fatal("console should be idle after releasing the active lease")
	}
}
