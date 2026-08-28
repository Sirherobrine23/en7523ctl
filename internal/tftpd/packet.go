package tftpd

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

type opcode uint16

const (
	opRRQ   opcode = 1
	opWRQ   opcode = 2
	opData  opcode = 3
	opAck   opcode = 4
	opError opcode = 5
	opOACK  opcode = 6
)

func (o opcode) String() string {
	switch o {
	case opRRQ:
		return "RRQ"
	case opWRQ:
		return "WRQ"
	case opData:
		return "DATA"
	case opAck:
		return "ACK"
	case opError:
		return "ERROR"
	case opOACK:
		return "OACK"
	}
	return fmt.Sprintf("opcode(%d)", uint16(o))
}

// Error codes from RFC 1350 and RFC 2347.
const (
	errNotDefined        uint16 = 0
	errFileNotFound      uint16 = 1
	errAccessViolation   uint16 = 2
	errDiskFull          uint16 = 3
	errIllegalOperation  uint16 = 4
	errUnknownTID        uint16 = 5
	errFileExists        uint16 = 6
	errNoSuchUser        uint16 = 7
	errOptionNegotiation uint16 = 8
)

const (
	// defaultBlockSize is the fixed data size of RFC 1350.
	defaultBlockSize = 512
	// minBlockSize and maxBlockSize are the RFC 2348 limits of blksize.
	minBlockSize = 8
	maxBlockSize = 65464
	// maxRequestSize bounds the datagram read on the request socket.
	maxRequestSize = 65535
	// headerSize is the opcode plus block number prefix of DATA packets.
	headerSize = 4
)

// Transfer modes of RFC 1350. The obsolete "mail" mode is rejected.
const (
	modeOctet    = "octet"
	modeNetascii = "netascii"
)

type option struct {
	Name  string
	Value string
}

type request struct {
	Op       opcode
	Filename string
	Mode     string
	Options  []option
}

func (r *request) lookup(name string) (string, bool) {
	for _, opt := range r.Options {
		if opt.Name == name {
			return opt.Value, true
		}
	}
	return "", false
}

// parseRequest decodes an RRQ or WRQ datagram, including the RFC 2347 option
// list. The last field is accepted without its NUL terminator because some
// bootloader clients omit it.
func parseRequest(pkt []byte) (*request, error) {
	op, ok := packetOpcode(pkt)
	if !ok {
		return nil, errors.New("packet is shorter than an opcode")
	}
	if op != opRRQ && op != opWRQ {
		return nil, fmt.Errorf("unexpected opcode %s", op)
	}
	fields := splitNullFields(pkt[2:])
	if len(fields) < 2 {
		return nil, errors.New("request is missing filename or mode")
	}
	req := &request{
		Op:       op,
		Filename: fields[0],
		Mode:     strings.ToLower(fields[1]),
	}
	rest := fields[2:]
	if len(rest)%2 != 0 {
		return nil, errors.New("request has an incomplete option pair")
	}
	for i := 0; i < len(rest); i += 2 {
		req.Options = append(req.Options, option{
			Name:  strings.ToLower(rest[i]),
			Value: rest[i+1],
		})
	}
	if req.Filename == "" {
		return nil, errors.New("request has an empty filename")
	}
	return req, nil
}

func splitNullFields(b []byte) []string {
	var out []string
	for len(b) > 0 {
		i := bytes.IndexByte(b, 0)
		if i < 0 {
			out = append(out, string(b))
			break
		}
		out = append(out, string(b[:i]))
		b = b[i+1:]
	}
	return out
}

func packetOpcode(pkt []byte) (opcode, bool) {
	if len(pkt) < 2 {
		return 0, false
	}
	return opcode(binary.BigEndian.Uint16(pkt[:2])), true
}

func encodeRequest(op opcode, filename, mode string, options []option) []byte {
	var buf bytes.Buffer
	var head [2]byte
	binary.BigEndian.PutUint16(head[:], uint16(op))
	buf.Write(head[:])
	buf.WriteString(filename)
	buf.WriteByte(0)
	buf.WriteString(mode)
	buf.WriteByte(0)
	for _, opt := range options {
		buf.WriteString(opt.Name)
		buf.WriteByte(0)
		buf.WriteString(opt.Value)
		buf.WriteByte(0)
	}
	return buf.Bytes()
}

func encodeData(block uint16, data []byte) []byte {
	out := make([]byte, headerSize+len(data))
	binary.BigEndian.PutUint16(out[0:2], uint16(opData))
	binary.BigEndian.PutUint16(out[2:4], block)
	copy(out[headerSize:], data)
	return out
}

func encodeAck(block uint16) []byte {
	out := make([]byte, 4)
	binary.BigEndian.PutUint16(out[0:2], uint16(opAck))
	binary.BigEndian.PutUint16(out[2:4], block)
	return out
}

func encodeError(code uint16, message string) []byte {
	out := make([]byte, 4, 4+len(message)+1)
	binary.BigEndian.PutUint16(out[0:2], uint16(opError))
	binary.BigEndian.PutUint16(out[2:4], code)
	out = append(out, message...)
	return append(out, 0)
}

func encodeOACK(options []option) []byte {
	var buf bytes.Buffer
	var head [2]byte
	binary.BigEndian.PutUint16(head[:], uint16(opOACK))
	buf.Write(head[:])
	for _, opt := range options {
		buf.WriteString(opt.Name)
		buf.WriteByte(0)
		buf.WriteString(opt.Value)
		buf.WriteByte(0)
	}
	return buf.Bytes()
}

func parseData(pkt []byte) (uint16, []byte, bool) {
	op, ok := packetOpcode(pkt)
	if !ok || op != opData || len(pkt) < headerSize {
		return 0, nil, false
	}
	return binary.BigEndian.Uint16(pkt[2:4]), pkt[headerSize:], true
}

func parseAck(pkt []byte) (uint16, bool) {
	op, ok := packetOpcode(pkt)
	if !ok || op != opAck || len(pkt) < 4 {
		return 0, false
	}
	return binary.BigEndian.Uint16(pkt[2:4]), true
}

func parseError(pkt []byte) (uint16, string, bool) {
	op, ok := packetOpcode(pkt)
	if !ok || op != opError || len(pkt) < 4 {
		return 0, "", false
	}
	message := ""
	if fields := splitNullFields(pkt[4:]); len(fields) > 0 {
		message = fields[0]
	}
	return binary.BigEndian.Uint16(pkt[2:4]), message, true
}

func parseOACK(pkt []byte) ([]option, error) {
	op, ok := packetOpcode(pkt)
	if !ok || op != opOACK {
		return nil, errors.New("packet is not an OACK")
	}
	fields := splitNullFields(pkt[2:])
	if len(fields)%2 != 0 {
		return nil, errors.New("OACK has an incomplete option pair")
	}
	options := make([]option, 0, len(fields)/2)
	for i := 0; i < len(fields); i += 2 {
		options = append(options, option{Name: strings.ToLower(fields[i]), Value: fields[i+1]})
	}
	return options, nil
}

// remoteError reports an error code returned by the peer.
type remoteError struct {
	Code    uint16
	Message string
}

func (e *remoteError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("peer reported error code %d", e.Code)
	}
	return fmt.Sprintf("peer reported error %d: %s", e.Code, e.Message)
}
