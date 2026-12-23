// Package srtlatest simulates a phone with several bonded links.
// It is only used for tests.
package srtlatest

import (
	"crypto/rand"
	"encoding/binary"
	mrand "math/rand/v2"
	"net"
	"sync/atomic"
	"time"
)

type Link struct {
	conn *net.UDPConn
	up   atomic.Bool
	Down atomic.Bool   // link is dead
	Loss atomic.Uint32 // loss in per mille
}

// Sender accepts SRT on Addr() and spreads it round-robin over the links.
type Sender struct {
	Links []*Link
	local *net.UDPConn
	peer  atomic.Pointer[net.UDPAddr]
}

func Start(server net.Addr, links int) (*Sender, error) {
	local, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, err
	}
	s := &Sender{local: local}
	dst := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: server.(*net.UDPAddr).Port}
	for range links {
		c, err := net.DialUDP("udp", nil, dst)
		if err != nil {
			return nil, err
		}
		s.Links = append(s.Links, &Link{conn: c})
	}
	first := s.Links[0].conn
	reg := binary.BigEndian.AppendUint16(nil, 0x9200)
	id := make([]byte, 256)
	_, _ = rand.Read(id)
	buf := make([]byte, 1500)
	_, _ = first.Write(append(reg, id...))
	_ = first.SetReadDeadline(time.Now().Add(3 * time.Second))
	n, err := first.Read(buf)
	if err != nil {
		return nil, err
	}
	_ = first.SetReadDeadline(time.Time{})
	reg2 := append([]byte(nil), buf[:n]...)
	for _, l := range s.Links {
		go s.back(l)
		_, _ = l.conn.Write(reg2)
	}
	for _, l := range s.Links {
		for i := 0; !l.up.Load() && i < 300; i++ {
			time.Sleep(10 * time.Millisecond)
		}
	}
	go s.forward()
	return s, nil
}

func (s *Sender) Addr() string { return s.local.LocalAddr().String() }

func (s *Sender) Close() {
	s.local.Close()
	for _, l := range s.Links {
		l.conn.Close()
	}
}

func (s *Sender) forward() {
	buf := make([]byte, 1500)
	rr := 0
	for {
		n, from, err := s.local.ReadFromUDP(buf)
		if err != nil {
			return
		}
		s.peer.Store(from)
		for range s.Links {
			rr = (rr + 1) % len(s.Links)
			l := s.Links[rr]
			if l.Down.Load() {
				continue
			}
			if mrand.Uint32N(1000) >= l.Loss.Load() {
				_, _ = l.conn.Write(buf[:n])
			}
			break
		}
	}
}

func (s *Sender) back(l *Link) {
	buf := make([]byte, 1500)
	for {
		n, err := l.conn.Read(buf)
		if err != nil {
			return
		}
		if n < 2 || l.Down.Load() {
			continue
		}
		switch t := binary.BigEndian.Uint16(buf); {
		case t == 0x9202:
			l.up.Store(true)
		case t>>8 >= 0x90 && t>>8 <= 0x92: // other SRTLA packets
		default:
			if p := s.peer.Load(); p != nil {
				_, _ = s.local.WriteToUDP(buf[:n], p)
			}
		}
	}
}
