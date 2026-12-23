package ingest

import (
	"log"
	"net"
	"sync"
	"sync/atomic"
	"time"

	srt "github.com/datarhei/gosrt"

	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/config"
	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/srtla"
)

// tsChunk is the usual SRT payload: seven MPEG-TS packets.
const tsChunk = 7 * 188

type access struct {
	cam  *Camera
	conf config.Camera
}

// Server holds all ingest listeners.
type Server struct {
	Cameras []*Camera
	byPub   map[string]access
	byRead  map[string]access
	all     []access

	srt   srt.Listener
	srtla *srtla.Server
	rtmp  net.Listener
	// OnOutput receives RTMP connections that carry the output key, meaning
	// the finished stream from OBS.
	OnOutput OutputHandler

	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]struct{}
}

func New(cams []config.Camera) *Server {
	s := &Server{byPub: map[string]access{}, byRead: map[string]access{}, conns: map[net.Conn]struct{}{}}
	for _, cc := range cams {
		a := access{NewCamera(cc.Name), cc}
		s.Cameras = append(s.Cameras, a.cam)
		s.byPub[cc.PublishKey] = a
		s.byRead[cc.ReadKey] = a
		s.all = append(s.all, a)
	}
	return s
}

// ListenSRT starts SRT and, if srtlaAddr is set, SRTLA in front of it.
func (s *Server) ListenSRT(addr, srtlaAddr string, latency time.Duration) error {
	cfg := srt.DefaultConfig()
	cfg.PeerIdleTimeout = 5 * time.Second // same as libsrt on phones
	cfg.Latency = latency
	cfg.ReceiverLatency = latency
	cfg.PeerLatency = latency
	ln, err := srt.Listen("srt", addr, cfg)
	if err != nil {
		return err
	}
	s.srt = ln
	if srtlaAddr != "" {
		host, port, _ := net.SplitHostPort(ln.Addr().String())
		if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
			host = "127.0.0.1"
		}
		if s.srtla, err = srtla.Listen(srtlaAddr, net.JoinHostPort(host, port)); err != nil {
			ln.Close()
			return err
		}
	}
	go func() {
		for {
			req, err := ln.Accept2()
			if err != nil {
				return
			}
			go s.handleSRT(req)
		}
	}()
	return nil
}

func (s *Server) SRTAddr() net.Addr   { return s.srt.Addr() }
func (s *Server) SRTLAAddr() net.Addr { return s.srtla.Addr() }

func (s *Server) handleSRT(req srt.ConnRequest) {
	a, publish, ok := s.authorize(req)
	if !ok {
		log.Printf("srt: connection refused (wrong key or passphrase)")
		req.Reject(srt.REJ_PEER)
		return
	}
	conn, err := req.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	if publish {
		s.receive(a.cam, conn)
	} else {
		deliver(a.cam, conn)
	}
}

// authorize: the key in the stream ID decides the camera and the direction.
// Without a key, only a sender that knows a camera's passphrase may publish.
func (s *Server) authorize(req srt.ConnRequest) (a access, publish, ok bool) {
	id := req.StreamId()
	a, publish = s.byPub[id]
	if !publish {
		if a, ok = s.byRead[id]; !ok {
			if req.IsEncrypted() {
				for _, a := range s.all {
					if a.conf.Passphrase != "" && req.SetPassphrase(a.conf.Passphrase) == nil {
						return a, true, true
					}
				}
			}
			return access{}, false, false
		}
	}
	if a.conf.Passphrase == "" {
		return a, publish, !req.IsEncrypted()
	}
	return a, publish, req.IsEncrypted() && req.SetPassphrase(a.conf.Passphrase) == nil
}

func (s *Server) receive(cam *Camera, conn srt.Conn) {
	var bytes, delivered, lost atomic.Uint64
	from := conn.RemoteAddr().String()
	proto := "SRT"
	if s.srtla.Links(from) != nil {
		proto = "SRTLA"
	}
	release, err := cam.publish(proto, func() Counters {
		var st srt.Statistics
		conn.Stats(&st)
		c := Counters{Bytes: bytes.Load(), Delivered: delivered.Load(), Lost: lost.Load(), RTT: st.Instantaneous.MsRTT}
		for _, l := range s.srtla.Links(from) {
			c.Links = append(c.Links, LinkCount{l.ID, l.RxBytes})
		}
		return c
	})
	if err != nil {
		log.Printf("%s: %v", cam.Name, err)
		return
	}
	defer release()
	log.Printf("%s: receiving over %s", cam.Name, proto)
	defer log.Printf("%s: stopped receiving", cam.Name)

	// gosrt does not count packets that are lost for good. They only show up
	// as gaps in the sequence numbers (method from go-irl, delivery.go).
	started := false
	var next uint32
	const mask = 1<<31 - 1
	for {
		p, err := conn.ReadPacket()
		if err != nil {
			return
		}
		sn := p.Header().PacketSequenceNumber.Val()
		if gap := (sn - next) & mask; started && gap < 1<<30 {
			lost.Add(uint64(gap))
		}
		next, started = (sn+1)&mask, true
		b := append([]byte(nil), p.Data()...)
		p.Decommission()
		delivered.Add(1)
		bytes.Add(uint64(len(b)))
		cam.send(b)
	}
}

func deliver(cam *Camera, conn srt.Conn) {
	r, leave := cam.subscribe()
	defer leave()
	log.Printf("%s: a reader connected", cam.Name)
	// Notices a disconnect even while no video is arriving.
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		for {
			p, err := conn.ReadPacket()
			if err != nil {
				return
			}
			p.Decommission()
		}
	}()
	for {
		select {
		case <-gone:
			return
		case b, ok := <-r.ch:
			if !ok {
				return
			}
			if _, err := conn.Write(b); err != nil {
				return
			}
		}
	}
}

func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	for c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
	if s.rtmp != nil {
		s.rtmp.Close()
	}
	if s.srtla != nil {
		s.srtla.Close()
	}
	if s.srt != nil {
		s.srt.Close()
	}
}
