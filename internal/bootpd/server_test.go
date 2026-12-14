package bootpd

import (
	"encoding/binary"
	"net"
	"testing"
	"time"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
)

func buildTestRequest(macStr string, msgType byte, requestedIP net.IP) []byte {
	buf := make([]byte, minBootpPacketLen)
	buf[0] = opBootRequest
	buf[1] = 1 // Ethernet
	buf[2] = 6 // MAC length
	binary.BigEndian.PutUint32(buf[4:8], 0x12345678)
	binary.BigEndian.PutUint16(buf[10:12], flagBroadcast)
	hw, _ := net.ParseMAC(macStr)
	copy(buf[28:34], hw)

	if msgType != 0 {
		copy(buf[236:240], dhcpMagicCookie)
		off := 240
		buf[off], buf[off+1], buf[off+2] = optMessageType, 1, msgType
		off += 3
		if requestedIP != nil {
			ip4 := requestedIP.To4()
			buf[off], buf[off+1] = optRequestedIP, 4
			copy(buf[off+2:off+6], ip4)
			off += 6
		}
		buf[off] = optEnd
	}
	return buf
}

func TestPureBOOTPAndDynamicOverride(t *testing.T) {
	srv, err := New(config.NetbootConfig{
		ServerIP:   "192.168.1.10",
		Netmask:    "255.255.255.0",
		RangeStart: "192.168.1.100",
		RangeEnd:   "192.168.1.105",
		LeaseTime:  config.Duration{Duration: 5 * time.Minute},
		BootFile:   "default-initramfs.bin",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	req := buildTestRequest("aa:bb:cc:dd:ee:01", 0, nil)
	replyRaw, dst, err := srv.HandlePacket(req)
	if err != nil {
		t.Fatalf("HandlePacket BOOTP: %v", err)
	}
	if dst.IP.String() != "255.255.255.255" || dst.Port != 68 {
		t.Fatalf("unexpected dst: %v", dst)
	}
	rep, err := parsePacket(replyRaw)
	if err != nil {
		t.Fatalf("parsePacket reply: %v", err)
	}
	if rep.op != opBootReply {
		t.Fatalf("op=%d, want %d", rep.op, opBootReply)
	}
	if rep.yiaddr.String() != "192.168.1.100" {
		t.Fatalf("yiaddr=%s, want 192.168.1.100", rep.yiaddr)
	}
	if rep.siaddr.String() != "192.168.1.10" {
		t.Fatalf("siaddr=%s, want 192.168.1.10", rep.siaddr)
	}
	if rep.file != "default-initramfs.bin" {
		t.Fatalf("file=%q, want default-initramfs.bin", rep.file)
	}
	if got := string(rep.options[optBootfileName]); got != "default-initramfs.bin" {
		t.Fatalf("opt 67=%q, want default-initramfs.bin", got)
	}

	// Override boot file in runtime without changing config default.
	srv.SetBootFile("custom-rb760igs.bin", true)
	replyRaw, _, err = srv.HandlePacket(req)
	if err != nil {
		t.Fatalf("HandlePacket after override: %v", err)
	}
	rep, err = parsePacket(replyRaw)
	if err != nil {
		t.Fatalf("parsePacket reply2: %v", err)
	}
	if rep.file != "custom-rb760igs.bin" {
		t.Fatalf("file=%q, want custom-rb760igs.bin", rep.file)
	}
	if st := srv.Status(); !st.Overridden || !st.TempFile || st.ConfigBootFile != "default-initramfs.bin" || st.ActiveBootFile != "custom-rb760igs.bin" {
		t.Fatalf("unexpected status after override: %+v", st)
	}

	// Reset override -> reverts to config default.
	prevName, prevTemp := srv.ResetBootFile()
	if prevName != "custom-rb760igs.bin" || !prevTemp {
		t.Fatalf("ResetBootFile returned (%q, %v)", prevName, prevTemp)
	}
	replyRaw, _, err = srv.HandlePacket(req)
	if err != nil {
		t.Fatalf("HandlePacket after reset: %v", err)
	}
	rep, _ = parsePacket(replyRaw)
	if rep.file != "default-initramfs.bin" {
		t.Fatalf("file=%q after reset, want default-initramfs.bin", rep.file)
	}
}

func TestDHCPFlowAndAuthoritativeNAK(t *testing.T) {
	srv, err := New(config.NetbootConfig{
		ServerIP:   "192.168.1.10",
		Netmask:    "255.255.255.0",
		RangeStart: "192.168.1.100",
		RangeEnd:   "192.168.1.101",
		BootFile:   "mikrotik.bin",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// DISCOVER -> OFFER
	disc := buildTestRequest("aa:bb:cc:dd:ee:02", dhcpDiscover, nil)
	offerRaw, _, err := srv.HandlePacket(disc)
	if err != nil {
		t.Fatalf("HandlePacket DISCOVER: %v", err)
	}
	offer, err := parsePacket(offerRaw)
	if err != nil {
		t.Fatalf("parsePacket OFFER: %v", err)
	}
	if mt, _ := offer.dhcpMessageType(); mt != dhcpOffer {
		t.Fatalf("msgType=%d, want DHCPOFFER", mt)
	}
	if offer.yiaddr.String() != "192.168.1.100" {
		t.Fatalf("offer yiaddr=%s, want 192.168.1.100", offer.yiaddr)
	}

	// REQUEST for offered IP -> ACK
	req := buildTestRequest("aa:bb:cc:dd:ee:02", dhcpRequest, net.ParseIP("192.168.1.100"))
	ackRaw, _, err := srv.HandlePacket(req)
	if err != nil {
		t.Fatalf("HandlePacket REQUEST: %v", err)
	}
	ack, _ := parsePacket(ackRaw)
	if mt, _ := ack.dhcpMessageType(); mt != dhcpAck {
		t.Fatalf("msgType=%d, want DHCPACK", mt)
	}
	if ack.file != "mikrotik.bin" {
		t.Fatalf("ack file=%q, want mikrotik.bin", ack.file)
	}

	// REQUEST for IP outside range -> authoritative NAK
	badReq := buildTestRequest("aa:bb:cc:dd:ee:03", dhcpRequest, net.ParseIP("10.0.0.50"))
	nakRaw, _, err := srv.HandlePacket(badReq)
	if err != nil {
		t.Fatalf("HandlePacket bad REQUEST: %v", err)
	}
	nak, _ := parsePacket(nakRaw)
	if mt, _ := nak.dhcpMessageType(); mt != dhcpNak {
		t.Fatalf("msgType=%d, want DHCPNAK", mt)
	}
}
