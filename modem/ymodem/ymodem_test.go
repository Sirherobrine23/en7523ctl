package ymodem

import (
	"bytes"
	"net"
	"testing"
	"time"
)

func TestCRC16(t *testing.T) {
	t.Run("without constant", func(t *testing.T) {
		data := []byte{72, 101, 108, 108, 111, 32, 87, 111, 114, 108, 100}
		if got, want := CRC16(data), uint16(39210); got != want {
			t.Fatalf("CRC16() = %d, want %d", got, want)
		}
	})

	t.Run("with constant", func(t *testing.T) {
		data := []byte{72, 101, 108, 108, 111, 32, 87, 111, 114, 108, 100}
		if got, want := CRC16Constant(data, 13), uint16(43803); got != want {
			t.Fatalf("CRC16Constant() = %d, want %d", got, want)
		}
	})
}

func TestSendReceiveWithProgress(t *testing.T) {
	sender, receiver := net.Pipe()
	defer sender.Close()
	defer receiver.Close()
	deadline := time.Now().Add(5 * time.Second)
	_ = sender.SetDeadline(deadline)
	_ = receiver.SetDeadline(deadline)

	input := bytes.Repeat([]byte("en7523-ymodem-"), 25000)
	sendDone := make(chan error, 1)
	var sendProgress Progress
	go func() {
		sendDone <- ModemSendWithProgress(sender, input, "firmware.bin", func(state Progress) {
			sendProgress = state
		})
	}()

	var receiveProgress Progress
	name, output, err := ModemReceiveWithProgress(receiver, func(state Progress) {
		receiveProgress = state
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-sendDone; err != nil {
		t.Fatal(err)
	}
	if name != "firmware.bin" {
		t.Fatalf("filename = %q", name)
	}
	if !bytes.Equal(output, input) {
		t.Fatal("received YMODEM data does not match the input")
	}
	if sendProgress.Bytes != int64(len(input)) || sendProgress.Total != int64(len(input)) {
		t.Fatalf("send progress = %+v", sendProgress)
	}
	if receiveProgress.Bytes != int64(len(input)) || receiveProgress.Total != int64(len(input)) {
		t.Fatalf("receive progress = %+v", receiveProgress)
	}
}
