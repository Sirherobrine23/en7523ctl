package tftpd

import (
	"bytes"
	"testing"
)

func TestParseRequestWithOptions(t *testing.T) {
	pkt := encodeRequest(opRRQ, "openwrt-airoha-en7523.bin", modeOctet, []option{
		{Name: "blksize", Value: "1428"},
		{Name: "tsize", Value: "0"},
	})
	req, err := parseRequest(pkt)
	if err != nil {
		t.Fatalf("parseRequest: %v", err)
	}
	if req.Op != opRRQ {
		t.Fatalf("opcode = %s, want RRQ", req.Op)
	}
	if req.Filename != "openwrt-airoha-en7523.bin" {
		t.Fatalf("filename = %q", req.Filename)
	}
	if req.Mode != modeOctet {
		t.Fatalf("mode = %q", req.Mode)
	}
	if value, ok := req.lookup("blksize"); !ok || value != "1428" {
		t.Fatalf("blksize = %q ok=%v", value, ok)
	}
	if _, ok := req.lookup("windowsize"); ok {
		t.Fatal("unexpected windowsize option")
	}
}

func TestParseRequestUppercaseMode(t *testing.T) {
	pkt := encodeRequest(opWRQ, "dump.bin", "OCTET", nil)
	req, err := parseRequest(pkt)
	if err != nil {
		t.Fatalf("parseRequest: %v", err)
	}
	if req.Mode != modeOctet {
		t.Fatalf("mode = %q, want octet", req.Mode)
	}
}

func TestParseRequestUnterminatedLastField(t *testing.T) {
	pkt := encodeRequest(opRRQ, "image.bin", modeOctet, []option{{Name: "blksize", Value: "512"}})
	// Some bootloaders omit the trailing NUL of the last option value.
	req, err := parseRequest(pkt[:len(pkt)-1])
	if err != nil {
		t.Fatalf("parseRequest: %v", err)
	}
	if value, _ := req.lookup("blksize"); value != "512" {
		t.Fatalf("blksize = %q", value)
	}
}

func TestParseRequestRejectsIncompleteOptions(t *testing.T) {
	pkt := encodeRequest(opRRQ, "image.bin", modeOctet, nil)
	pkt = append(pkt, "blksize\x00"...)
	if _, err := parseRequest(pkt); err == nil {
		t.Fatal("expected an error for an incomplete option pair")
	}
}

func TestParseRequestRejectsEmptyFilename(t *testing.T) {
	pkt := encodeRequest(opRRQ, "", modeOctet, nil)
	if _, err := parseRequest(pkt); err == nil {
		t.Fatal("expected an error for an empty filename")
	}
}

func TestDataAckRoundTrip(t *testing.T) {
	payload := []byte("EN7523DRAMC")
	block, data, ok := parseData(encodeData(4242, payload))
	if !ok {
		t.Fatal("parseData failed")
	}
	if block != 4242 {
		t.Fatalf("block = %d", block)
	}
	if !bytes.Equal(data, payload) {
		t.Fatalf("data = %q", data)
	}

	if ack, ok := parseAck(encodeAck(7)); !ok || ack != 7 {
		t.Fatalf("parseAck = %d ok=%v", ack, ok)
	}
}

func TestErrorRoundTrip(t *testing.T) {
	code, message, ok := parseError(encodeError(errFileExists, "image.bin already exists"))
	if !ok {
		t.Fatal("parseError failed")
	}
	if code != errFileExists {
		t.Fatalf("code = %d", code)
	}
	if message != "image.bin already exists" {
		t.Fatalf("message = %q", message)
	}
}

func TestOACKRoundTrip(t *testing.T) {
	options, err := parseOACK(encodeOACK([]option{
		{Name: "blksize", Value: "1428"},
		{Name: "tsize", Value: "16777216"},
	}))
	if err != nil {
		t.Fatalf("parseOACK: %v", err)
	}
	if len(options) != 2 || options[0].Name != "blksize" || options[1].Value != "16777216" {
		t.Fatalf("options = %+v", options)
	}
}
