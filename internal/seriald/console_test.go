package seriald

import (
	"context"
	"errors"
	"testing"
)

func TestConsoleSessionsAreShared(t *testing.T) {
	port := &ManagedPort{}
	first, err := port.AcquireConsole(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()

	second, err := port.AcquireConsole(context.Background(), false)
	if err != nil {
		t.Fatalf("second shared console session: %v", err)
	}
	defer second.Release()

	if port.ConsoleActive() {
		t.Fatal("shared console sessions must not mark the UART exclusive")
	}
	if first.Context().Err() != nil || second.Context().Err() != nil {
		t.Fatal("opening another console must not cancel an existing session")
	}
}

func TestTransferLeaseIsExclusiveAndBlocksInteractiveWrite(t *testing.T) {
	port := &ManagedPort{}
	lease, err := port.AcquireTransfer(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()

	if !port.TransferActive() || !port.ConsoleActive() {
		t.Fatal("active transfer should report the UART locked")
	}
	if _, err := port.AcquireTransfer(context.Background()); !errors.Is(err, ErrTransferBusy) {
		t.Fatalf("second transfer error = %v, want ErrTransferBusy", err)
	}
	if _, err := port.Write([]byte("x")); !errors.Is(err, ErrTransferBusy) {
		t.Fatalf("interactive write error = %v, want ErrTransferBusy", err)
	}

	lease.Release()
	if port.TransferActive() {
		t.Fatal("transfer lock remained active after release")
	}
}
