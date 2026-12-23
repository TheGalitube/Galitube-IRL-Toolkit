// SPDX-License-Identifier: AGPL-3.0-only
//
// Derived from go-irl v4.0.0 (srtla.go), https://github.com/e04/go-irl,
// which is based on https://github.com/irlserver/srtla.
// Changed in 2026 for the Galitube IRL Toolkit: globals replaced by Server,
// lookup by address table, smaller buffers, mapping to cameras.

// Package srtla joins several network links of one sender back into a single
// SRT stream and forwards it to an SRT server.
package srtla

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"log"
	"net"
	"net/netip"
	"sync"
	"time"
)

const (
	mtu       = 1500
	srtMinLen = 16

	typeSRTACK    = 0x8002
	typeSRTNAK    = 0x8003
	typeKeepalive = 0x9000
	typeACK       = 0x9100
	typeReg1      = 0x9200
	typeReg2      = 0x9201
	typeReg3      = 0x9202
	typeRegErr    = 0x9210
	typeRegNGP    = 0x9211

	idLen  = 256
	regLen = 2 + idLen

	ackInterval = 10 // packets per SRTLA ACK
	maxLinks    = 16
	maxGroups   = 32

	cleanupPeriod   = time.Second
	pendingTimeout  = 10 * time.Second // group without a single link
	linkTimeout     = 15 * time.Second
	keepalivePeriod = time.Second
	keepaliveGap    = 50 * time.Millisecond // at most one reply within this time

	sockBuf = 4 << 20 // the kernel caps this at net.core.rmem_max
)

type groupID [idLen]byte

type link struct {
	id       uint64
	addr     netip.AddrPort
	group    *group
	lastRecv time.Time
	lastEcho time.Time
	rxBytes  uint64
	ackLog   [ackInterval]uint32
	ackN     int
}

type group struct {
	id      groupID
	creator netip.AddrPort // prevents registering twice
	created time.Time
	links   []*link
	last    netip.AddrPort // most recently active link
	srt     *net.UDPConn   // connection to the SRT server
}

// LinkStats describes a link without its IP address, so the address never
// shows up in the dashboard or, by accident, on stream.
type LinkStats struct {
	ID      uint64
	RxBytes uint64
}

type Server struct {
	sock   *net.UDPConn
	target *net.UDPAddr

	mu       sync.Mutex
	groups   map[groupID]*group
	links    map[netip.AddrPort]*link
	creators map[netip.AddrPort]*group
	nextID   uint64
	done     chan struct{}
	once     sync.Once
}

// Listen accepts SRTLA on addr and forwards SRT to target.
func Listen(addr, target string) (*Server, error) {
	la, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, err
	}
	ta, err := net.ResolveUDPAddr("udp", target)
	if err != nil {
		return nil, err
	}
	sock, err := net.ListenUDP("udp", la)
	if err != nil {
		return nil, err
	}
	_ = sock.SetReadBuffer(sockBuf)
	_ = sock.SetWriteBuffer(sockBuf)
	s := &Server{
		sock: sock, target: ta, done: make(chan struct{}),
		groups: map[groupID]*group{}, links: map[netip.AddrPort]*link{},
		creators: map[netip.AddrPort]*group{},
	}
	go s.read()
	go s.janitor()
	return s, nil
}

func (s *Server) Addr() net.Addr { return s.sock.LocalAddr() }

func (s *Server) Close() {
	s.once.Do(func() {
		close(s.done)
		s.sock.Close()
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, g := range s.groups {
			s.drop(g)
		}
	})
}

// Links returns the links of the SRT stream that reaches the SRT server from
// the source address from. It is empty for plain SRT.
func (s *Server) Links(from string) []LinkStats {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, g := range s.groups {
		if g.srt == nil || g.srt.LocalAddr().String() != from {
			continue
		}
		out := make([]LinkStats, len(g.links))
		for i, l := range g.links {
			out[i] = LinkStats{l.id, l.rxBytes}
		}
		return out
	}
	return nil
}

func (s *Server) read() {
	buf := make([]byte, mtu)
	for {
		n, addr, err := s.sock.ReadFromUDPAddrPort(buf)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			continue // e.g. an ICMP error from a phone that is gone
		}
		s.handle(buf[:n], addr, time.Now())
	}
}

func kind(p []byte) uint16 {
	if len(p) < 2 {
		return 0
	}
	return binary.BigEndian.Uint16(p)
}

func (s *Server) sendType(t uint16, to netip.AddrPort) {
	_, _ = s.sock.WriteToUDPAddrPort(binary.BigEndian.AppendUint16(nil, t), to)
}

func (s *Server) handle(p []byte, addr netip.AddrPort, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	switch {
	case len(p) == regLen && kind(p) == typeReg1:
		s.registerGroup(p, addr, now)
		return
	case len(p) == regLen && kind(p) == typeReg2:
		s.registerLink(p, addr, now)
		return
	}
	l := s.links[addr]
	if l == nil {
		return
	}
	l.lastRecv = now
	l.rxBytes += uint64(len(p))
	if kind(p) == typeKeepalive {
		// Without a gap this turns into an endless ping-pong with a sender
		// that also answers every keepalive.
		if now.Sub(l.lastEcho) >= keepaliveGap {
			l.lastEcho = now
			_, _ = s.sock.WriteToUDPAddrPort(p, addr)
		}
		return
	}
	if len(p) < srtMinLen {
		return
	}
	g := l.group
	g.last = addr
	if sn := binary.BigEndian.Uint32(p); sn>>31 == 0 {
		s.ack(l, sn)
	}
	if g.srt == nil {
		c, err := net.DialUDP("udp", nil, s.target)
		if err != nil {
			log.Printf("srtla: SRT server not reachable: %v", err)
			s.drop(g)
			return
		}
		_ = c.SetReadBuffer(sockBuf)
		_ = c.SetWriteBuffer(sockBuf)
		g.srt = c
		go s.readBack(g, c)
	}
	if _, err := g.srt.Write(p); err != nil {
		log.Printf("srtla: forwarding failed: %v", err)
		s.drop(g)
	}
}

func (s *Server) registerGroup(p []byte, addr netip.AddrPort, now time.Time) {
	if len(s.groups) >= maxGroups || s.links[addr] != nil || s.creators[addr] != nil {
		s.sendType(typeRegErr, addr)
		return
	}
	g := &group{creator: addr, created: now, last: addr}
	copy(g.id[:idLen/2], p[2:])
	_, _ = rand.Read(g.id[idLen/2:])
	s.groups[g.id] = g
	s.creators[addr] = g
	out := binary.BigEndian.AppendUint16(make([]byte, 0, regLen), typeReg2)
	_, _ = s.sock.WriteToUDPAddrPort(append(out, g.id[:]...), addr)
}

func (s *Server) registerLink(p []byte, addr netip.AddrPort, now time.Time) {
	g := s.groups[groupID(p[2:])]
	if g == nil {
		s.sendType(typeRegNGP, addr)
		return
	}
	l := s.links[addr]
	if c := s.creators[addr]; (l != nil && l.group != g) || (c != nil && c != g) ||
		(l == nil && len(g.links) >= maxLinks) {
		s.sendType(typeRegErr, addr)
		return
	}
	if l == nil {
		s.nextID++
		l = &link{id: s.nextID, addr: addr, group: g}
		s.links[addr] = l
		g.links = append(g.links, l)
		log.Printf("srtla: link %d registered (%d active)", l.id, len(g.links))
	}
	l.lastRecv = now
	g.last = addr
	s.sendType(typeReg3, addr)
}

func (s *Server) ack(l *link, sn uint32) {
	l.ackLog[l.ackN] = sn
	if l.ackN++; l.ackN < ackInterval {
		return
	}
	l.ackN = 0
	var p [4 + 4*ackInterval]byte
	binary.BigEndian.PutUint32(p[:], typeACK<<16)
	for i, v := range l.ackLog {
		binary.BigEndian.PutUint32(p[4+4*i:], v)
	}
	_, _ = s.sock.WriteToUDPAddrPort(p[:], l.addr)
}

// readBack carries replies from the SRT server to the phone.
func (s *Server) readBack(g *group, c *net.UDPConn) {
	buf := make([]byte, mtu)
	var to []netip.AddrPort
	for {
		n, err := c.Read(buf)
		if err != nil {
			s.mu.Lock()
			s.drop(g)
			s.mu.Unlock()
			return
		}
		if n < srtMinLen {
			continue
		}
		s.mu.Lock()
		to = to[:0]
		if k := kind(buf[:n]); k == typeSRTACK || k == typeSRTNAK {
			// Over every link, in case one of them is dead.
			for _, l := range g.links {
				to = append(to, l.addr)
			}
		} else {
			to = append(to, g.last)
		}
		s.mu.Unlock()
		for _, a := range to {
			_, _ = s.sock.WriteToUDPAddrPort(buf[:n], a)
		}
	}
}

func (s *Server) janitor() {
	t := time.NewTicker(cleanupPeriod)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case now := <-t.C:
			s.clean(now)
		}
	}
}

func (s *Server) clean(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, g := range s.groups {
		keep := g.links[:0]
		for _, l := range g.links {
			idle := now.Sub(l.lastRecv)
			if idle >= linkTimeout {
				delete(s.links, l.addr)
				log.Printf("srtla: link %d gone", l.id)
				continue
			}
			if idle >= keepalivePeriod {
				s.sendType(typeKeepalive, l.addr)
			}
			keep = append(keep, l)
		}
		clear(g.links[len(keep):])
		g.links = keep
		if len(g.links) == 0 && now.Sub(g.created) > pendingTimeout {
			s.drop(g)
		}
	}
}

// drop removes a group. s.mu must be held.
func (s *Server) drop(g *group) {
	if s.groups[g.id] != g {
		return
	}
	delete(s.groups, g.id)
	delete(s.creators, g.creator)
	for _, l := range g.links {
		delete(s.links, l.addr)
	}
	if g.srt != nil {
		g.srt.Close()
	}
}
