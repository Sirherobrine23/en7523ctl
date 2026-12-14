package bootpd

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
)

// Lease records one IP address assigned by the BOOTP/DHCP server.
type Lease struct {
	MAC      string    `json:"mac"`
	IP       string    `json:"ip"`
	BootFile string    `json:"boot_file,omitempty"`
	LastSeen time.Time `json:"last_seen"`
	Expires  time.Time `json:"expires"`
}

// Stats counts BOOTP/DHCP packets handled since the server started.
type Stats struct {
	Requests uint64 `json:"requests"`
	Replies  uint64 `json:"replies"`
	Errors   uint64 `json:"errors"`
}

// Status is a JSON-serializable snapshot of the BOOTP/DHCP server state.
type Status struct {
	Running        bool    `json:"running"`
	Listen         string  `json:"listen"`
	Interface      string  `json:"interface,omitempty"`
	ServerIP       string  `json:"server_ip"`
	Netmask        string  `json:"netmask"`
	RangeStart     string  `json:"range_start"`
	RangeEnd       string  `json:"range_end"`
	LeaseSeconds   int     `json:"lease_seconds"`
	ConfigBootFile string  `json:"config_boot_file"`
	ActiveBootFile string  `json:"active_boot_file"`
	Overridden     bool    `json:"overridden"`
	TempFile       bool    `json:"temp_file"`
	Leases         []Lease `json:"leases"`
	Stats          Stats   `json:"stats"`
}

type Server struct {
	cfg        config.NetbootConfig
	serverIP   net.IP
	netmask    net.IP
	rangeStart uint32
	rangeEnd   uint32
	leaseDur   time.Duration

	conn *net.UDPConn

	mu             sync.RWMutex
	running        bool
	configBootFile string
	overrideFile   string
	overrideTemp   bool
	leases         map[string]*Lease // keyed by normalized lowercase MAC
	stats          Stats
}

// New validates the configuration and prepares the BOOTP/DHCP server.
// The socket is not bound until Listen or ListenAndServe is called.
func New(cfg config.NetbootConfig) (*Server, error) {
	if cfg.Listen == "" {
		cfg.Listen = "0.0.0.0:67"
	}
	if cfg.Netmask == "" {
		cfg.Netmask = "255.255.255.0"
	}
	if cfg.RangeStart == "" {
		cfg.RangeStart = "192.168.1.100"
	}
	if cfg.RangeEnd == "" {
		cfg.RangeEnd = "192.168.1.200"
	}
	if cfg.LeaseTime.Duration <= 0 {
		cfg.LeaseTime.Duration = 10 * time.Minute
	}

	serverIPStr := strings.TrimSpace(cfg.ServerIP)
	if serverIPStr == "" && cfg.Interface != "" {
		detected, err := interfaceIPv4(cfg.Interface)
		if err != nil {
			return nil, fmt.Errorf("netboot.server_ip is empty and could not detect IPv4 on %q: %w", cfg.Interface, err)
		}
		serverIPStr = detected.String()
	}
	serverIP := parseIPv4(serverIPStr)
	if serverIP == nil {
		return nil, fmt.Errorf("invalid netboot.server_ip %q", cfg.ServerIP)
	}
	netmask := parseIPv4(cfg.Netmask)
	if netmask == nil {
		return nil, fmt.Errorf("invalid netboot.netmask %q", cfg.Netmask)
	}
	startIP := parseIPv4(cfg.RangeStart)
	if startIP == nil {
		return nil, fmt.Errorf("invalid netboot.range_start %q", cfg.RangeStart)
	}
	endIP := parseIPv4(cfg.RangeEnd)
	if endIP == nil {
		return nil, fmt.Errorf("invalid netboot.range_end %q", cfg.RangeEnd)
	}
	startU32 := ipv4ToUint32(startIP)
	endU32 := ipv4ToUint32(endIP)
	if startU32 > endU32 {
		return nil, fmt.Errorf("netboot.range_start (%s) is greater than range_end (%s)", startIP, endIP)
	}

	cfg.ServerIP = serverIP.String()
	cfg.Netmask = netmask.String()
	cfg.RangeStart = startIP.String()
	cfg.RangeEnd = endIP.String()

	return &Server{
		cfg:            cfg,
		serverIP:       serverIP,
		netmask:        netmask,
		rangeStart:     startU32,
		rangeEnd:       endU32,
		leaseDur:       cfg.LeaseTime.Duration,
		configBootFile: strings.TrimSpace(cfg.BootFile),
		leases:         make(map[string]*Lease),
	}, nil
}

// Listen binds the UDP/67 socket (optionally pinned to cfg.Interface).
func (s *Server) Listen() error {
	if s.conn != nil {
		return errors.New("netboot server is already listening")
	}
	conn, err := listenUDP(s.cfg.Listen, s.cfg.Interface)
	if err != nil {
		return fmt.Errorf("listen netboot: %w", err)
	}
	s.conn = conn
	return nil
}

// ListenAndServe binds the socket and serves BOOTP/DHCP requests until ctx is cancelled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	if s.conn == nil {
		if err := s.Listen(); err != nil {
			return err
		}
	}
	return s.Serve(ctx)
}

// Serve handles incoming BOOTP/DHCP packets on the bound socket until ctx is cancelled.
func (s *Server) Serve(ctx context.Context) error {
	if s.conn == nil {
		return errors.New("netboot server is not listening")
	}
	defer s.conn.Close()

	s.mu.Lock()
	s.running = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()

	log.Printf("netboot BOOTP/DHCP server listening on %s iface=%q server_ip=%s range=%s-%s boot_file=%q",
		s.conn.LocalAddr(), s.cfg.Interface, s.serverIP, s.cfg.RangeStart, s.cfg.RangeEnd, s.ActiveBootFile())

	go func() {
		<-ctx.Done()
		_ = s.conn.Close()
	}()

	buf := make([]byte, 1500)
	for {
		n, remote, err := s.conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			s.incErrors()
			log.Printf("netboot read error: %v", err)
			continue
		}
		reply, dst, err := s.HandlePacket(buf[:n])
		if err != nil {
			s.incErrors()
			if s.cfg.LogPackets {
				log.Printf("netboot packet from %s ignored: %v", remote, err)
			}
			continue
		}
		if len(reply) == 0 || dst == nil {
			continue
		}
		if _, err := s.conn.WriteToUDP(reply, dst); err != nil {
			s.incErrors()
			log.Printf("netboot send reply to %s failed: %v", dst, err)
			continue
		}
	}
}

// ActiveBootFile returns the boot filename currently advertised to BOOTP/DHCP clients.
func (s *Server) ActiveBootFile() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.overrideFile != "" {
		return s.overrideFile
	}
	return s.configBootFile
}

// SetBootFile overrides the configured boot filename in memory without touching
// the configuration file. It returns the previous override name and whether it
// was backed by a temporary file.
func (s *Server) SetBootFile(name string, temp bool) (prevName string, prevTemp bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prevName = s.overrideFile
	prevTemp = s.overrideTemp
	s.overrideFile = strings.TrimSpace(name)
	s.overrideTemp = temp && s.overrideFile != ""
	log.Printf("netboot boot_file override set: file=%q temp=%t (config_default=%q)", s.overrideFile, s.overrideTemp, s.configBootFile)
	return prevName, prevTemp
}

// ResetBootFile clears any runtime override so the server falls back to the
// boot_file configured in config.json.
func (s *Server) ResetBootFile() (prevName string, prevTemp bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prevName = s.overrideFile
	prevTemp = s.overrideTemp
	s.overrideFile = ""
	s.overrideTemp = false
	log.Printf("netboot boot_file override cleared (active=%q)", s.configBootFile)
	return prevName, prevTemp
}

// Status returns an immutable snapshot of the BOOTP/DHCP server state.
func (s *Server) Status() Status {
	s.mu.RLock()
	defer s.mu.RUnlock()

	listen := s.cfg.Listen
	if s.conn != nil {
		listen = s.conn.LocalAddr().String()
	}
	active := s.configBootFile
	if s.overrideFile != "" {
		active = s.overrideFile
	}

	leases := make([]Lease, 0, len(s.leases))
	for _, l := range s.leases {
		leases = append(leases, *l)
	}
	sort.Slice(leases, func(i, j int) bool {
		return leases[i].LastSeen.After(leases[j].LastSeen)
	})

	return Status{
		Running:        s.running,
		Listen:         listen,
		Interface:      s.cfg.Interface,
		ServerIP:       s.serverIP.String(),
		Netmask:        s.netmask.String(),
		RangeStart:     s.cfg.RangeStart,
		RangeEnd:       s.cfg.RangeEnd,
		LeaseSeconds:   int(s.leaseDur.Seconds()),
		ConfigBootFile: s.configBootFile,
		ActiveBootFile: active,
		Overridden:     s.overrideFile != "",
		TempFile:       s.overrideTemp,
		Leases:         leases,
		Stats:          s.stats,
	}
}

// HandlePacket parses a raw BOOTP/DHCP request and produces the reply packet
// and UDP destination address. A nil reply with nil error means the packet was
// validly ignored (e.g. a reply from another server or a DHCPRELEASE).
func (s *Server) HandlePacket(raw []byte) ([]byte, *net.UDPAddr, error) {
	req, err := parsePacket(raw)
	if err != nil {
		return nil, nil, err
	}
	if req.op != opBootRequest {
		return nil, nil, nil
	}

	now := time.Now()
	mac := strings.ToLower(req.mac().String())
	msgType, isDHCP := req.dhcpMessageType()

	s.mu.Lock()
	s.stats.Requests++
	bootFile := s.configBootFile
	if s.overrideFile != "" {
		bootFile = s.overrideFile
	}
	s.mu.Unlock()

	if !isDHCP {
		// Pure BOOTP request (MikroTik RouterBOOT --bootp-dynamic).
		ip, ok := s.allocateLease(mac, nil, bootFile, now)
		if !ok {
			return nil, nil, fmt.Errorf("no free IPs in range %s-%s for BOOTP client %s", s.cfg.RangeStart, s.cfg.RangeEnd, mac)
		}
		reply := encodeReply(req, 0, ip, s.serverIP, s.netmask, uint32(s.leaseDur.Seconds()), bootFile)
		dst := replyDestination(req, 0)
		s.incReplies()
		log.Printf("netboot BOOTP mac=%s -> yiaddr=%s siaddr=%s file=%q", mac, ip, s.serverIP, bootFile)
		return reply, dst, nil
	}

	// If a DHCP client explicitly targeted a different server ID, ignore it.
	if sid := req.serverID(); sid != nil && !sid.Equal(s.serverIP) {
		return nil, nil, nil
	}

	switch msgType {
	case dhcpDiscover:
		ip, ok := s.allocateLease(mac, req.requestedIP(), bootFile, now)
		if !ok {
			return nil, nil, fmt.Errorf("no free IPs in range %s-%s for %s", s.cfg.RangeStart, s.cfg.RangeEnd, mac)
		}
		reply := encodeReply(req, dhcpOffer, ip, s.serverIP, s.netmask, uint32(s.leaseDur.Seconds()), bootFile)
		dst := replyDestination(req, dhcpOffer)
		s.incReplies()
		log.Printf("netboot DHCPDISCOVER mac=%s -> DHCPOFFER yiaddr=%s siaddr=%s file=%q", mac, ip, s.serverIP, bootFile)
		return reply, dst, nil

	case dhcpRequest:
		requested := req.requestedIP()
		if requested == nil && req.ciaddr != nil && !req.ciaddr.IsUnspecified() {
			requested = req.ciaddr
		}
		// Authoritative mode: NAK requests for IPs outside our configured range.
		if requested != nil && !s.inRange(requested) {
			reply := encodeReply(req, dhcpNak, nil, s.serverIP, s.netmask, 0, "")
			dst := replyDestination(req, dhcpNak)
			s.incReplies()
			log.Printf("netboot DHCPREQUEST mac=%s requested=%s -> DHCPNAK (outside range)", mac, requested)
			return reply, dst, nil
		}
		ip, ok := s.allocateLease(mac, requested, bootFile, now)
		if !ok {
			reply := encodeReply(req, dhcpNak, nil, s.serverIP, s.netmask, 0, "")
			dst := replyDestination(req, dhcpNak)
			s.incReplies()
			log.Printf("netboot DHCPREQUEST mac=%s -> DHCPNAK (pool exhausted)", mac)
			return reply, dst, nil
		}
		reply := encodeReply(req, dhcpAck, ip, s.serverIP, s.netmask, uint32(s.leaseDur.Seconds()), bootFile)
		dst := replyDestination(req, dhcpAck)
		s.incReplies()
		log.Printf("netboot DHCPREQUEST mac=%s -> DHCPACK yiaddr=%s siaddr=%s file=%q", mac, ip, s.serverIP, bootFile)
		return reply, dst, nil

	case dhcpRelease:
		s.mu.Lock()
		delete(s.leases, mac)
		s.mu.Unlock()
		if s.cfg.LogPackets {
			log.Printf("netboot DHCPRELEASE mac=%s", mac)
		}
		return nil, nil, nil

	case dhcpInform:
		reply := encodeReply(req, dhcpAck, nil, s.serverIP, s.netmask, 0, bootFile)
		dst := replyDestination(req, dhcpAck)
		s.incReplies()
		if s.cfg.LogPackets {
			log.Printf("netboot DHCPINFORM mac=%s -> DHCPACK file=%q", mac, bootFile)
		}
		return reply, dst, nil

	default:
		if s.cfg.LogPackets {
			log.Printf("netboot ignoring %s from mac=%s", dhcpTypeName(msgType), mac)
		}
		return nil, nil, nil
	}
}

func (s *Server) allocateLease(mac string, requested net.IP, bootFile string, now time.Time) (net.IP, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// 1. Honor requested IP if it is in range and not actively held by another MAC.
	if requested != nil && s.inRange(requested) {
		reqStr := requested.String()
		conflict := false
		for otherMAC, l := range s.leases {
			if otherMAC != mac && l.IP == reqStr && l.Expires.After(now) {
				conflict = true
				break
			}
		}
		if !conflict {
			s.leases[mac] = &Lease{
				MAC:      mac,
				IP:       reqStr,
				BootFile: bootFile,
				LastSeen: now,
				Expires:  now.Add(s.leaseDur),
			}
			return requested, true
		}
	}

	// 2. Reuse existing lease for this MAC.
	if existing, ok := s.leases[mac]; ok {
		existing.BootFile = bootFile
		existing.LastSeen = now
		existing.Expires = now.Add(s.leaseDur)
		return parseIPv4(existing.IP), true
	}

	// 3. Allocate the first unused (or expired) IP in [rangeStart, rangeEnd].
	inUse := make(map[uint32]bool, len(s.leases))
	for _, l := range s.leases {
		if l.Expires.After(now) {
			if ip := parseIPv4(l.IP); ip != nil {
				inUse[ipv4ToUint32(ip)] = true
			}
		}
	}
	for cur := s.rangeStart; cur <= s.rangeEnd; cur++ {
		if !inUse[cur] {
			ip := uint32ToIPv4(cur)
			s.leases[mac] = &Lease{
				MAC:      mac,
				IP:       ip.String(),
				BootFile: bootFile,
				LastSeen: now,
				Expires:  now.Add(s.leaseDur),
			}
			return ip, true
		}
	}
	return nil, false
}

func (s *Server) inRange(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	v := ipv4ToUint32(ip4)
	return v >= s.rangeStart && v <= s.rangeEnd
}

func (s *Server) incReplies() {
	s.mu.Lock()
	s.stats.Replies++
	s.mu.Unlock()
}

func (s *Server) incErrors() {
	s.mu.Lock()
	s.stats.Errors++
	s.mu.Unlock()
}

func replyDestination(req *packet, msgType byte) *net.UDPAddr {
	if req.giaddr != nil && !req.giaddr.IsUnspecified() {
		return &net.UDPAddr{IP: req.giaddr, Port: 67}
	}
	if msgType != dhcpNak && req.ciaddr != nil && !req.ciaddr.IsUnspecified() && (req.flags&flagBroadcast) == 0 {
		return &net.UDPAddr{IP: req.ciaddr, Port: 68}
	}
	return &net.UDPAddr{IP: net.IPv4bcast, Port: 68}
}

func parseIPv4(s string) net.IP {
	ip := net.ParseIP(strings.TrimSpace(s))
	if ip == nil {
		return nil
	}
	return ip.To4()
}

func ipv4ToUint32(ip net.IP) uint32 {
	ip4 := ip.To4()
	return binary.BigEndian.Uint32(ip4)
}

func uint32ToIPv4(v uint32) net.IP {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	return net.IPv4(b[0], b[1], b[2], b[3]).To4()
}

func interfaceIPv4(ifaceName string) (net.IP, error) {
	iface, err := net.InterfaceByName(ifaceName)
	if err != nil {
		return nil, err
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return nil, err
	}
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip4 := ip.To4(); ip4 != nil && !ip4.IsLoopback() {
			return ip4, nil
		}
	}
	return nil, fmt.Errorf("no IPv4 address assigned to interface %q", ifaceName)
}
