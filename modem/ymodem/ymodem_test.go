package ymodem

import (
	"testing"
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
