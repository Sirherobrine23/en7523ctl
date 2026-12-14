// Package bootpd implements a lightweight pure-Go BOOTP/DHCP server tailored
// for netbooting devices such as MikroTik RouterBOOT or U-Boot clients.
package bootpd

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
)

const (
	opBootRequest = 1
	opBootReply   = 2

	minBootpHeaderLen = 236
	minBootpPacketLen = 300

	flagBroadcast uint16 = 0x8000

	optPad          byte = 0
	optSubnetMask   byte = 1
	optRequestedIP  byte = 50
	optLeaseTime    byte = 51
	optMessageType  byte = 53
	optServerID     byte = 54
	optTFTPServer   byte = 66
	optBootfileName byte = 67
	optEnd          byte = 255

	dhcpDiscover byte = 1
	dhcpOffer    byte = 2
	dhcpRequest  byte = 3
	dhcpDecline  byte = 4
	dhcpAck      byte = 5
	dhcpNak      byte = 6
	dhcpRelease  byte = 7
	dhcpInform   byte = 8
)

var dhcpMagicCookie = []byte{99, 130, 83, 99}

type packet struct {
	op      byte
	htype   byte
	hlen    byte
	hops    byte
	xid     uint32
	secs    uint16
	flags   uint16
	ciaddr  net.IP
	yiaddr  net.IP
	siaddr  net.IP
	giaddr  net.IP
	chaddr  [16]byte
	sname   string
	file    string
	options map[byte][]byte
}

func (p *packet) mac() net.HardwareAddr {
	n := int(p.hlen)
	if n <= 0 || n > len(p.chaddr) {
		n = 6
	}
	hw := make(net.HardwareAddr, n)
	copy(hw, p.chaddr[:n])
	return hw
}

func (p *packet) dhcpMessageType() (byte, bool) {
	v, ok := p.options[optMessageType]
	if !ok || len(v) < 1 {
		return 0, false
	}
	return v[0], true
}

func (p *packet) requestedIP() net.IP {
	v, ok := p.options[optRequestedIP]
	if !ok || len(v) != 4 {
		return nil
	}
	return net.IPv4(v[0], v[1], v[2], v[3]).To4()
}

func (p *packet) serverID() net.IP {
	v, ok := p.options[optServerID]
	if !ok || len(v) != 4 {
		return nil
	}
	return net.IPv4(v[0], v[1], v[2], v[3]).To4()
}

func parsePacket(raw []byte) (*packet, error) {
	if len(raw) < minBootpHeaderLen {
		return nil, fmt.Errorf("packet too short: %d bytes", len(raw))
	}
	p := &packet{
		op:      raw[0],
		htype:   raw[1],
		hlen:    raw[2],
		hops:    raw[3],
		xid:     binary.BigEndian.Uint32(raw[4:8]),
		secs:    binary.BigEndian.Uint16(raw[8:10]),
		flags:   binary.BigEndian.Uint16(raw[10:12]),
		ciaddr:  net.IPv4(raw[12], raw[13], raw[14], raw[15]).To4(),
		yiaddr:  net.IPv4(raw[16], raw[17], raw[18], raw[19]).To4(),
		siaddr:  net.IPv4(raw[20], raw[21], raw[22], raw[23]).To4(),
		giaddr:  net.IPv4(raw[24], raw[25], raw[26], raw[27]).To4(),
		sname:   cString(raw[44:108]),
		file:    cString(raw[108:236]),
		options: make(map[byte][]byte),
	}
	copy(p.chaddr[:], raw[28:44])

	if len(raw) >= minBootpHeaderLen+4 && bytes.Equal(raw[236:240], dhcpMagicCookie) {
		opts := raw[240:]
		for i := 0; i < len(opts); {
			code := opts[i]
			i++
			if code == optPad {
				continue
			}
			if code == optEnd {
				break
			}
			if i >= len(opts) {
				return nil, errors.New("truncated dhcp option length")
			}
			length := int(opts[i])
			i++
			if i+length > len(opts) {
				return nil, fmt.Errorf("truncated dhcp option %d", code)
			}
			val := make([]byte, length)
			copy(val, opts[i:i+length])
			p.options[code] = val
			i += length
		}
	}
	return p, nil
}

func cString(b []byte) string {
	if before, _, ok := bytes.Cut(b, []byte{0}); ok {
		return string(before)
	}
	return string(b)
}

func encodeReply(req *packet, msgType byte, yiaddr, siaddr, netmask net.IP, leaseSeconds uint32, bootFile string) []byte {
	buf := make([]byte, minBootpHeaderLen, minBootpPacketLen+128)
	buf[0] = opBootReply
	buf[1] = req.htype
	buf[2] = req.hlen
	buf[3] = 0
	binary.BigEndian.PutUint32(buf[4:8], req.xid)
	binary.BigEndian.PutUint16(buf[8:10], 0)
	binary.BigEndian.PutUint16(buf[10:12], req.flags)

	if req.ciaddr != nil {
		if ip4 := req.ciaddr.To4(); ip4 != nil && msgType == dhcpAck && yiaddr == nil {
			copy(buf[12:16], ip4)
		}
	}
	if yiaddr != nil {
		if ip4 := yiaddr.To4(); ip4 != nil {
			copy(buf[16:20], ip4)
		}
	}
	if siaddr != nil && msgType != dhcpNak {
		if ip4 := siaddr.To4(); ip4 != nil {
			copy(buf[20:24], ip4)
		}
	}
	if req.giaddr != nil {
		if ip4 := req.giaddr.To4(); ip4 != nil {
			copy(buf[24:28], ip4)
		}
	}
	copy(buf[28:44], req.chaddr[:])

	if bootFile != "" && msgType != dhcpNak {
		// Legacy BOOTP file field is 128 bytes, null-terminated.
		n := len(bootFile)
		if n > 127 {
			n = 127
		}
		copy(buf[108:108+n], bootFile[:n])
	}

	buf = append(buf, dhcpMagicCookie...)

	appendOpt := func(code byte, val []byte) {
		if len(val) > 255 {
			val = val[:255]
		}
		buf = append(buf, code, byte(len(val)))
		buf = append(buf, val...)
	}

	if msgType != 0 {
		appendOpt(optMessageType, []byte{msgType})
		if si4 := siaddr.To4(); si4 != nil {
			appendOpt(optServerID, si4)
		}
		if msgType == dhcpOffer || msgType == dhcpAck {
			if yiaddr != nil && leaseSeconds > 0 {
				var lt [4]byte
				binary.BigEndian.PutUint32(lt[:], leaseSeconds)
				appendOpt(optLeaseTime, lt[:])
			}
			if nm4 := netmask.To4(); nm4 != nil {
				appendOpt(optSubnetMask, nm4)
			}
			if bootFile != "" {
				if si4 := siaddr.To4(); si4 != nil {
					appendOpt(optTFTPServer, []byte(si4.String()))
				}
				appendOpt(optBootfileName, []byte(bootFile))
			}
		}
	} else {
		// Pure BOOTP reply (e.g. MikroTik RouterBOOT).
		if nm4 := netmask.To4(); nm4 != nil {
			appendOpt(optSubnetMask, nm4)
		}
		if bootFile != "" {
			if si4 := siaddr.To4(); si4 != nil {
				appendOpt(optTFTPServer, []byte(si4.String()))
			}
			appendOpt(optBootfileName, []byte(bootFile))
		}
	}

	buf = append(buf, optEnd)
	if len(buf) < minBootpPacketLen {
		pad := make([]byte, minBootpPacketLen-len(buf))
		buf = append(buf, pad...)
	}
	return buf
}

func dhcpTypeName(t byte) string {
	switch t {
	case 0:
		return "BOOTP"
	case dhcpDiscover:
		return "DHCPDISCOVER"
	case dhcpOffer:
		return "DHCPOFFER"
	case dhcpRequest:
		return "DHCPREQUEST"
	case dhcpDecline:
		return "DHCPDECLINE"
	case dhcpAck:
		return "DHCPACK"
	case dhcpNak:
		return "DHCPNAK"
	case dhcpRelease:
		return "DHCPRELEASE"
	case dhcpInform:
		return "DHCPINFORM"
	default:
		return fmt.Sprintf("DHCP(%d)", t)
	}
}
