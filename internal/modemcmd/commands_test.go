package modemcmd

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

func TestExpandFileMetadata(t *testing.T) {
	commands := Commands{
		PreSend:  "xmdm a1000000 {fileSizeHex} {fileSize}",
		PostSend: "echo {fileName} {remoteName}",
	}
	got, err := commands.Expand("/tmp/image one.bin", "remote.bin", 0x1abc)
	if err != nil {
		t.Fatal(err)
	}
	if got.PreSend != "xmdm a1000000 1abc 6844" || got.PostSend != "echo image one.bin remote.bin" {
		t.Fatalf("expanded commands = %+v", got)
	}
	commands.PostSend = "go {fileSizHex}"
	if _, err := commands.Expand("image.bin", "image.bin", 0); err == nil {
		t.Fatal("unknown post-send placeholder accepted")
	}
}

func TestCommandsRunOrderAndFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "failure"}[fail], func(t *testing.T) {
			var uart bytes.Buffer
			transferError := errors.New("transfer failed")
			commands := Commands{PreSend: "xmdm a1000000 1abc", PostSend: "go a1000000\r\n"}
			err := commands.Run(context.Background(), &uart, func() error {
				if uart.String() != "xmdm a1000000 1abc\r" {
					t.Fatalf("UART before transfer = %q", uart.String())
				}
				uart.WriteString("frames")
				if fail {
					return transferError
				}
				return nil
			})
			want := "xmdm a1000000 1abc\rframes"
			if fail {
				if !errors.Is(err, transferError) {
					t.Fatalf("error = %v", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				want += "go a1000000\r\n"
			}
			if uart.String() != want {
				t.Fatalf("UART = %q, want %q", uart.String(), want)
			}
		})
	}
}

func TestCanceledCommandsDoNotWrite(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var uart bytes.Buffer
	err := (Commands{PreSend: "load", PostSend: "go"}).Run(ctx, &uart, func() error {
		t.Fatal("transfer started after cancellation")
		return nil
	})
	if !errors.Is(err, context.Canceled) || uart.Len() != 0 {
		t.Fatalf("error = %v, UART = %q", err, uart.String())
	}
}
