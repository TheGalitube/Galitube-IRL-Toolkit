package srtla

import (
	"encoding/binary"
	"net"
	"net/netip"
	"testing"
	"time"
)

// If the peer answers every keepalive, that must not become an endless
// ping-pong. In an end-to-end test it cost half a CPU core.
func TestKeepaliveEchoStops(t *testing.T) {
	s, err := Listen("127.0.0.1:0", "127.0.0.1:9")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c, err := net.DialUDP("udp4", nil, s.Addr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	from := c.LocalAddr().(*net.UDPAddr).AddrPort()
	addr := netip.AddrPortFrom(netip.AddrFrom4(from.Addr().Unmap().As4()), from.Port())
	g := &group{created: time.Now()}
	l := &link{id: 1, addr: addr, group: g, lastRecv: time.Now()}
	g.links = []*link{l}
	s.mu.Lock()
	s.groups[g.id] = g
	s.links[addr] = l
	s.mu.Unlock()

	_, _ = c.Write(binary.BigEndian.AppendUint16(nil, typeKeepalive))
	_ = c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	buf := make([]byte, 100)
	n := 0
	for {
		k, err := c.Read(buf)
		if err != nil {
			break
		}
		n++
		_, _ = c.Write(buf[:k])
	}
	if n < 1 || n > 12 {
		t.Fatalf("%d replies in 0.5 s, expected a few", n)
	}
}
