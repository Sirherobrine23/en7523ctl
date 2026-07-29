package xmodem

import (
	"bytes"
	"errors"
	"fmt"
	"io"
)

const SOH byte = 0x01
const STX byte = 0x02
const EOT byte = 0x04
const ACK byte = 0x06
const NAK byte = 0x15
const POLL byte = 0x43

const SHORT_PACKET_PAYLOAD_LEN = 128
const LONG_PACKET_PAYLOAD_LEN = 1024

// Progress describes an acknowledged XMODEM data block. Total is zero while
// receiving because the XMODEM protocol does not carry the file size.
type Progress struct {
	Bytes       int64
	Total       int64
	Block       int
	TotalBlocks int
	Retries     int
}

type ProgressFunc func(Progress)

func CRC16(data []byte) uint16 {
	var u16CRC uint16

	for _, character := range data {
		part := uint16(character)

		u16CRC ^= part << 8
		for i := 0; i < 8; i++ {
			if u16CRC&0x8000 > 0 {
				u16CRC = u16CRC<<1 ^ 0x1021
			} else {
				u16CRC <<= 1
			}
		}
	}

	return u16CRC
}

func CRC16Constant(data []byte, length int) uint16 {
	var u16CRC uint16

	for _, character := range data {
		part := uint16(character)

		u16CRC ^= part << 8
		for i := 0; i < 8; i++ {
			if u16CRC&0x8000 > 0 {
				u16CRC = u16CRC<<1 ^ 0x1021
			} else {
				u16CRC <<= 1
			}
		}
	}

	for c := 0; c < length-len(data); c++ {
		u16CRC ^= uint16(EOT) << 8
		for i := 0; i < 8; i++ {
			if u16CRC&0x8000 > 0 {
				u16CRC = u16CRC<<1 ^ 0x1021
			} else {
				u16CRC <<= 1
			}
		}
	}

	return u16CRC
}

func sendBlock(c io.ReadWriter, block int, data []byte, packetPayloadLen int) error {
	startByte := SOH
	if packetPayloadLen == LONG_PACKET_PAYLOAD_LEN {
		startByte = STX
	}
	if _, err := c.Write([]byte{startByte, uint8(block % 256), uint8(255 - (block % 256))}); err != nil {
		return err
	}

	packet := make([]byte, packetPayloadLen+2)
	copy(packet, data)
	for i := len(data); i < packetPayloadLen; i++ {
		packet[i] = EOT
	}
	crc := CRC16Constant(data, packetPayloadLen)
	packet[packetPayloadLen] = byte(crc >> 8)
	packet[packetPayloadLen+1] = byte(crc)
	return writeAll(c, packet)
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

// ModemSend preserves the original block callback API. New callers should use
// ModemSendWithProgress when byte-level progress is required.
func ModemSend(c io.ReadWriter, data []byte, callback func(int)) error {
	return modemSend(c, data, SHORT_PACKET_PAYLOAD_LEN, callback, nil)
}

func ModemSend1K(c io.ReadWriter, data []byte, callback func(int)) error {
	return modemSend(c, data, LONG_PACKET_PAYLOAD_LEN, callback, nil)
}

func ModemSendWithProgress(c io.ReadWriter, data []byte, progress ProgressFunc) error {
	return modemSend(c, data, SHORT_PACKET_PAYLOAD_LEN, nil, progress)
}

func ModemSend1KWithProgress(c io.ReadWriter, data []byte, progress ProgressFunc) error {
	return modemSend(c, data, LONG_PACKET_PAYLOAD_LEN, nil, progress)
}

func modemSend(c io.ReadWriter, data []byte, packetPayloadLen int, legacy func(int), progress ProgressFunc) error {
	response := make([]byte, 1)
	for response[0] != POLL {
		if _, err := io.ReadFull(c, response); err != nil {
			return err
		}
	}

	blocks := (len(data) + packetPayloadLen - 1) / packetPayloadLen
	if progress != nil {
		progress(Progress{Total: int64(len(data)), TotalBlocks: blocks})
	}

	failed := 0
	currentBlock := 0
	for currentBlock < blocks {
		if failed >= 10 {
			return fmt.Errorf("xmodem block %d was rejected too many times", currentBlock+1)
		}
		if legacy != nil {
			legacy(currentBlock)
		}
		start := currentBlock * packetPayloadLen
		end := min(start+packetPayloadLen, len(data))
		if err := sendBlock(c, currentBlock+1, data[start:end], packetPayloadLen); err != nil {
			return err
		}
		if _, err := io.ReadFull(c, response); err != nil {
			return err
		}
		if response[0] != ACK {
			failed++
			if progress != nil {
				progress(Progress{
					Bytes:       int64(start),
					Total:       int64(len(data)),
					Block:       currentBlock,
					TotalBlocks: blocks,
					Retries:     failed,
				})
			}
			continue
		}

		currentBlock++
		failed = 0
		if progress != nil {
			progress(Progress{
				Bytes:       int64(min(currentBlock*packetPayloadLen, len(data))),
				Total:       int64(len(data)),
				Block:       currentBlock,
				TotalBlocks: blocks,
			})
		}
	}

	for attempt := 0; attempt < 10; attempt++ {
		if _, err := c.Write([]byte{EOT}); err != nil {
			return err
		}
		if _, err := io.ReadFull(c, response); err != nil {
			return err
		}
		switch response[0] {
		case ACK:
			return nil
		case NAK:
			continue
		default:
			return fmt.Errorf("unexpected XMODEM EOT response 0x%02x", response[0])
		}
	}
	return errors.New("xmodem EOT was not acknowledged")
}

func ModemReceive(c io.ReadWriter) ([]byte, error) {
	return ModemReceiveWithProgress(c, nil)
}

func ModemReceiveWithProgress(c io.ReadWriter, progress ProgressFunc) ([]byte, error) {
	var data bytes.Buffer
	one := make([]byte, 1)

	if _, err := c.Write([]byte{POLL}); err != nil {
		return nil, err
	}
	if progress != nil {
		progress(Progress{})
	}

	block := 0
	for {
		if _, err := io.ReadFull(c, one); err != nil {
			return nil, err
		}
		packetType := one[0]
		if packetType == EOT {
			if _, err := c.Write([]byte{ACK}); err != nil {
				return nil, err
			}
			break
		}

		packetSize := 0
		switch packetType {
		case SOH:
			packetSize = SHORT_PACKET_PAYLOAD_LEN
		case STX:
			packetSize = LONG_PACKET_PAYLOAD_LEN
		default:
			if _, err := c.Write([]byte{NAK}); err != nil {
				return nil, err
			}
			continue
		}

		header := make([]byte, 2)
		if _, err := io.ReadFull(c, header); err != nil {
			return nil, err
		}
		packetCount, inverseCount := header[0], header[1]
		if inverseCount+packetCount != 255 {
			if _, err := c.Write([]byte{NAK}); err != nil {
				return nil, err
			}
			continue
		}

		packet := make([]byte, packetSize)
		if _, err := io.ReadFull(c, packet); err != nil {
			return nil, err
		}
		crcBytes := make([]byte, 2)
		if _, err := io.ReadFull(c, crcBytes); err != nil {
			return nil, err
		}
		crc := uint16(crcBytes[0])<<8 | uint16(crcBytes[1])
		if CRC16(packet) != crc {
			if _, err := c.Write([]byte{NAK}); err != nil {
				return nil, err
			}
			continue
		}

		data.Write(packet)
		if _, err := c.Write([]byte{ACK}); err != nil {
			return nil, err
		}
		block++
		if progress != nil {
			progress(Progress{Bytes: int64(data.Len()), Block: block})
		}
	}

	return data.Bytes(), nil
}
