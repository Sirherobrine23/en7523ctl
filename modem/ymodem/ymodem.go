package ymodem

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
)

const SOH byte = 0x01
const STX byte = 0x02
const EOT byte = 0x04
const ACK byte = 0x06
const NAK byte = 0x15
const POLL byte = 0x43

const SHORT_PACKET_PAYLOAD_LEN = 128
const LONG_PACKET_PAYLOAD_LEN = 1024

var InvalidPacket = errors.New("invalid packet")

// Progress describes an acknowledged YMODEM data block.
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
		u16CRC ^= uint16(character) << 8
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
		u16CRC ^= uint16(character) << 8
		for i := 0; i < 8; i++ {
			if u16CRC&0x8000 > 0 {
				u16CRC = u16CRC<<1 ^ 0x1021
			} else {
				u16CRC <<= 1
			}
		}
	}
	for i := len(data); i < length; i++ {
		u16CRC ^= uint16(EOT) << 8
		for bit := 0; bit < 8; bit++ {
			if u16CRC&0x8000 > 0 {
				u16CRC = u16CRC<<1 ^ 0x1021
			} else {
				u16CRC <<= 1
			}
		}
	}
	return u16CRC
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

func sendBlock(c io.ReadWriter, block int, data []byte) error {
	if len(data) > LONG_PACKET_PAYLOAD_LEN {
		return fmt.Errorf("ymodem block is too large: %d", len(data))
	}
	if _, err := c.Write([]byte{STX, byte(block), byte(255 - byte(block))}); err != nil {
		return err
	}

	packet := make([]byte, LONG_PACKET_PAYLOAD_LEN+2)
	copy(packet, data)
	for i := len(data); i < LONG_PACKET_PAYLOAD_LEN; i++ {
		packet[i] = EOT
	}
	crc := CRC16Constant(data, LONG_PACKET_PAYLOAD_LEN)
	packet[LONG_PACKET_PAYLOAD_LEN] = byte(crc >> 8)
	packet[LONG_PACKET_PAYLOAD_LEN+1] = byte(crc)
	return writeAll(c, packet)
}

func readControl(c io.Reader, expected byte, description string) error {
	one := make([]byte, 1)
	if _, err := io.ReadFull(c, one); err != nil {
		return err
	}
	if one[0] != expected {
		return fmt.Errorf("%s: received 0x%02x, expected 0x%02x", description, one[0], expected)
	}
	return nil
}

func ModemSend(c io.ReadWriter, data []byte, filename string) error {
	return ModemSendWithProgress(c, data, filename, nil)
}

func ModemSendWithProgress(c io.ReadWriter, data []byte, filename string, progress ProgressFunc) error {
	if err := readControl(c, POLL, "waiting for receiver poll"); err != nil {
		return err
	}

	header := make([]byte, 0, LONG_PACKET_PAYLOAD_LEN)
	header = append(header, filename...)
	header = append(header, 0)
	header = append(header, strconv.FormatInt(int64(len(data)), 10)...)
	if len(header) > LONG_PACKET_PAYLOAD_LEN {
		return errors.New("ymodem filename and metadata exceed one header block")
	}
	headerBlock := make([]byte, LONG_PACKET_PAYLOAD_LEN)
	copy(headerBlock, header)
	if err := sendBlock(c, 0, headerBlock); err != nil {
		return err
	}
	if err := readControl(c, ACK, "waiting for header acknowledgement"); err != nil {
		return err
	}
	if err := readControl(c, POLL, "waiting for data poll"); err != nil {
		return err
	}

	blocks := (len(data) + LONG_PACKET_PAYLOAD_LEN - 1) / LONG_PACKET_PAYLOAD_LEN
	if progress != nil {
		progress(Progress{Total: int64(len(data)), TotalBlocks: blocks})
	}
	one := make([]byte, 1)
	for block := 0; block < blocks; block++ {
		start := block * LONG_PACKET_PAYLOAD_LEN
		end := min(start+LONG_PACKET_PAYLOAD_LEN, len(data))
		retries := 0
		for {
			if retries >= 10 {
				return fmt.Errorf("ymodem block %d was rejected too many times", block+1)
			}
			if err := sendBlock(c, block+1, data[start:end]); err != nil {
				return err
			}
			if _, err := io.ReadFull(c, one); err != nil {
				return err
			}
			if one[0] == ACK {
				break
			}
			retries++
			if progress != nil {
				progress(Progress{
					Bytes:       int64(start),
					Total:       int64(len(data)),
					Block:       block,
					TotalBlocks: blocks,
					Retries:     retries,
				})
			}
		}
		if progress != nil {
			progress(Progress{
				Bytes:       int64(end),
				Total:       int64(len(data)),
				Block:       block + 1,
				TotalBlocks: blocks,
			})
		}
	}

	if _, err := c.Write([]byte{EOT}); err != nil {
		return err
	}
	if err := readControl(c, NAK, "waiting for first EOT response"); err != nil {
		return err
	}
	if _, err := c.Write([]byte{EOT}); err != nil {
		return err
	}
	if err := readControl(c, ACK, "waiting for final EOT acknowledgement"); err != nil {
		return err
	}
	if err := readControl(c, POLL, "waiting for batch terminator poll"); err != nil {
		return err
	}
	if err := sendBlock(c, 0, make([]byte, LONG_PACKET_PAYLOAD_LEN)); err != nil {
		return err
	}
	return readControl(c, ACK, "waiting for batch terminator acknowledgement")
}

type packet struct {
	data  []byte
	block byte
	eot   bool
}

func receivePacket(c io.ReadWriter) (packet, error) {
	one := make([]byte, 1)
	if _, err := io.ReadFull(c, one); err != nil {
		return packet{}, err
	}
	if one[0] == EOT {
		return packet{eot: true}, nil
	}

	packetSize := 0
	switch one[0] {
	case SOH:
		packetSize = SHORT_PACKET_PAYLOAD_LEN
	case STX:
		packetSize = LONG_PACKET_PAYLOAD_LEN
	default:
		if _, err := c.Write([]byte{NAK}); err != nil {
			return packet{}, err
		}
		return packet{}, InvalidPacket
	}

	header := make([]byte, 2)
	if _, err := io.ReadFull(c, header); err != nil {
		return packet{}, err
	}
	if header[0]+header[1] != 255 {
		if _, err := c.Write([]byte{NAK}); err != nil {
			return packet{}, err
		}
		return packet{}, InvalidPacket
	}

	data := make([]byte, packetSize)
	if _, err := io.ReadFull(c, data); err != nil {
		return packet{}, err
	}
	crcBytes := make([]byte, 2)
	if _, err := io.ReadFull(c, crcBytes); err != nil {
		return packet{}, err
	}
	crc := uint16(crcBytes[0])<<8 | uint16(crcBytes[1])
	if CRC16(data) != crc {
		if _, err := c.Write([]byte{NAK}); err != nil {
			return packet{}, err
		}
		return packet{}, InvalidPacket
	}
	if _, err := c.Write([]byte{ACK}); err != nil {
		return packet{}, err
	}
	return packet{data: data, block: header[0]}, nil
}

func ModemReceive(c io.ReadWriter) (string, []byte, error) {
	return ModemReceiveWithProgress(c, nil)
}

func ModemReceiveWithProgress(c io.ReadWriter, progress ProgressFunc) (string, []byte, error) {
	if _, err := c.Write([]byte{POLL}); err != nil {
		return "", nil, err
	}

	var header packet
	for {
		pkt, err := receivePacket(c)
		if errors.Is(err, InvalidPacket) {
			continue
		}
		if err != nil {
			return "", nil, err
		}
		header = pkt
		break
	}
	if header.eot || len(header.data) == 0 {
		return "", nil, errors.New("ymodem sender ended before the file header")
	}

	filenameEnd := bytes.IndexByte(header.data, 0)
	if filenameEnd < 0 {
		return "", nil, errors.New("ymodem header does not contain a filename terminator")
	}
	filename := string(header.data[:filenameEnd])
	metadata := header.data[filenameEnd+1:]
	if end := bytes.IndexByte(metadata, 0); end >= 0 {
		metadata = metadata[:end]
	}
	fields := bytes.Fields(metadata)
	if len(fields) == 0 {
		return "", nil, errors.New("ymodem header does not contain a file size")
	}
	filesize, err := strconv.ParseInt(string(fields[0]), 10, 64)
	if err != nil || filesize < 0 {
		return "", nil, fmt.Errorf("invalid ymodem file size %q", fields[0])
	}
	blocks := int((filesize + LONG_PACKET_PAYLOAD_LEN - 1) / LONG_PACKET_PAYLOAD_LEN)
	if progress != nil {
		progress(Progress{Total: filesize, TotalBlocks: blocks})
	}

	if _, err := c.Write([]byte{POLL}); err != nil {
		return "", nil, err
	}
	var data bytes.Buffer
	block := 0
	for {
		pkt, err := receivePacket(c)
		if errors.Is(err, InvalidPacket) {
			continue
		}
		if err != nil {
			return "", nil, err
		}
		if pkt.eot {
			break
		}
		data.Write(pkt.data)
		block++
		if progress != nil {
			progress(Progress{
				Bytes:       min(int64(data.Len()), filesize),
				Total:       filesize,
				Block:       block,
				TotalBlocks: blocks,
			})
		}
	}

	if _, err := c.Write([]byte{NAK}); err != nil {
		return "", nil, err
	}
	if err := readControl(c, EOT, "waiting for second EOT"); err != nil {
		return "", nil, err
	}
	if _, err := c.Write([]byte{ACK, POLL}); err != nil {
		return "", nil, err
	}
	for {
		_, err := receivePacket(c)
		if errors.Is(err, InvalidPacket) {
			continue
		}
		if err != nil {
			return "", nil, err
		}
		break
	}

	if filesize > int64(data.Len()) {
		return "", nil, fmt.Errorf("ymodem transfer ended at %d bytes, expected %d", data.Len(), filesize)
	}
	result := data.Bytes()[:int(filesize)]
	if progress != nil {
		progress(Progress{Bytes: filesize, Total: filesize, Block: blocks, TotalBlocks: blocks})
	}
	return filename, result, nil
}
