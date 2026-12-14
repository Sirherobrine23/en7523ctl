//go:build !linux

package bootpd

import (
	"fmt"
	"net"
)

func listenUDP(listenAddr, ifaceName string) (*net.UDPConn, error) {
	if ifaceName != "" {
		return nil, fmt.Errorf("binding netboot to interface %q is only supported on Linux", ifaceName)
	}
	addr, err := net.ResolveUDPAddr("udp4", listenAddr)
	if err != nil {
		return nil, err
	}
	return net.ListenUDP("udp4", addr)
}
