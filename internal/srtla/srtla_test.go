package srtla

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
	"time"
)

type client struct {
	t *testing.T
	*net.UDPConn
}

func dial(t *testing.T, s *Server) client {
	t.Helper()
	c, err := net.DialUDP("udp", nil, s.Addr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return client{t, c}
}

func (c client) send(typ uint16, body []byte) {
	c.Write(append(binary.BigEndian.AppendUint16(nil, typ), body...))
}

func (c client) recv() []byte {
	c.t.Helper()
	b := make([]byte, mtu)
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := c.Read(b)
	if err != nil {
		c.t.Fatal(err)
	}
	return b[:n]
}

func (c client) expect(typ uint16) []byte {
	c.t.Helper()
	p := c.recv()
	if kind(p) != typ {
		c.t.Fatalf("type %x, want %x", kind(p), typ)
	}
	return p[2:]
}

func setup(t *testing.T) (*Server, *net.UDPConn) {
	t.Helper()
	down, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	s, err := Listen("127.0.0.1:0", down.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(); down.Close() })
	return s, down
}

func data(sn uint32) []byte {
	return append(binary.BigEndian.AppendUint32(nil, sn), make([]byte, 28)...)
}

func TestBonding(t *testing.T) {
	s, down := setup(t)
	a, b := dial(t, s), dial(t, s)
	id := bytes.Repeat([]byte{7}, idLen)
	a.send(typeReg1, id)
	full := a.expect(typeReg2)
	if !bytes.Equal(full[:idLen/2], id[:idLen/2]) || bytes.Equal(full, id) {
		t.Fatal("group ID completed incorrectly")
	}
	a.send(typeReg2, full)
	a.expect(typeReg3)
	b.send(typeReg2, full)
	b.expect(typeReg3)

	// Ten data packets on a produce one SRTLA ACK on a.
	buf := make([]byte, mtu)
	var from net.Addr
	for i := range uint32(10) {
		a.Write(data(100 + i))
		down.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, f, err := down.ReadFrom(buf)
		if err != nil || binary.BigEndian.Uint32(buf[:n]) != 100+i {
			t.Fatal("packet not forwarded", err)
		}
		from = f
	}
	ack := a.expect(typeACK)
	if binary.BigEndian.Uint32(ack[2:]) != 100 || binary.BigEndian.Uint32(ack[38:]) != 109 {
		t.Fatalf("ACK %x", ack)
	}
	if got := s.Links(from.String()); len(got) != 2 || got[0].RxBytes == 0 {
		t.Fatalf("links %+v", got)
	}

	// An ACK from the SRT server uses both links, other packets only the last one.
	srtAck := append([]byte{0x80, 0x02}, make([]byte, 20)...)
	down.WriteTo(srtAck, from)
	a.expect(typeSRTACK)
	b.expect(typeSRTACK)
	b.Write(data(110))
	down.ReadFrom(buf)
	down.WriteTo(append([]byte{0x80, 0x06}, make([]byte, 20)...), from)
	b.expect(0x8006)

	// A dead link disappears, the group stays.
	s.mu.Lock()
	for _, l := range s.links {
		if l.ackN == 0 {
			l.lastRecv = time.Now().Add(-time.Minute)
		}
	}
	s.mu.Unlock()
	s.clean(time.Now())
	if got := s.Links(from.String()); len(got) != 1 {
		t.Fatalf("after failure: %+v", got)
	}
}

func TestRejects(t *testing.T) {
	s, _ := setup(t)
	a := dial(t, s)
	a.Write(data(1)) // unknown sender: no reply, no crash
	a.Write([]byte{0x90})
	a.send(typeReg2, make([]byte, idLen))
	a.expect(typeRegNGP)
	a.send(typeReg1, make([]byte, idLen))
	a.expect(typeReg2)
	a.send(typeReg1, make([]byte, idLen))
	a.expect(typeRegErr)
	for range maxGroups - 1 {
		c := dial(t, s)
		c.send(typeReg1, make([]byte, idLen))
		c.expect(typeReg2)
	}
	c := dial(t, s)
	c.send(typeReg1, make([]byte, idLen))
	c.expect(typeRegErr)
	s.clean(time.Now().Add(time.Minute)) // abandoned registrations free up space
	c.send(typeReg1, make([]byte, idLen))
	c.expect(typeReg2)
}
