package xmodem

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
	deadline := time.Now().Add(3 * time.Second)
	_ = sender.SetDeadline(deadline)
	_ = receiver.SetDeadline(deadline)

	input := bytes.Repeat([]byte("en7523-xmodem-"), 137)
	sendDone := make(chan error, 1)
	var sendProgress Progress
	go func() {
		sendDone <- ModemSend1KWithProgress(sender, input, func(state Progress) {
			sendProgress = state
		})
	}()

	var receiveProgress Progress
	output, err := ModemReceiveWithProgress(receiver, func(state Progress) {
		receiveProgress = state
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-sendDone; err != nil {
		t.Fatal(err)
	}
	if len(output) < len(input) || !bytes.Equal(output[:len(input)], input) {
		t.Fatal("received XMODEM data does not match the input prefix")
	}
	if sendProgress.Bytes != int64(len(input)) || sendProgress.Total != int64(len(input)) {
		t.Fatalf("send progress = %+v", sendProgress)
	}
	if receiveProgress.Bytes != int64(len(output)) || receiveProgress.Total != 0 {
		t.Fatalf("receive progress = %+v", receiveProgress)
	}
}
