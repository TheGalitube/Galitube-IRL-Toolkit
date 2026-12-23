package ingest

import (
	"errors"
	"fmt"
	"log"
	"net"
	"path"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortmplib"
	"github.com/bluenviron/gortmplib/pkg/codecs"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"
	tscodecs "github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts/codecs"
)

const rtmpTimeout = 10 * time.Second

// OutputHandler takes over streams whose key it accepts. Handle blocks until
// the stream ends.
type OutputHandler interface {
	Accepts(key string) bool
	Handle(r *gortmplib.Reader, read func() error) error
}

func (s *Server) ListenRTMP(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	s.rtmp = ln
	slots := make(chan struct{}, 32)
	go func() {
		for {
			c, err := ln.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err != nil {
				time.Sleep(100 * time.Millisecond)
				continue
			}
			select {
			case slots <- struct{}{}:
			default:
				c.Close()
				continue
			}
			go func() {
				defer func() { <-slots }()
				if err := s.handleRTMP(c); err != nil {
					log.Printf("rtmp: %v", err)
				}
			}()
		}
	}()
	return nil
}

func (s *Server) RTMPAddr() net.Addr { return s.rtmp.Addr() }

func (s *Server) handleRTMP(c net.Conn) (err error) {
	defer c.Close()
	// Broken data from one sender must never bring down the whole server.
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("broken stream: %v", p)
		}
	}()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.conns[c] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
	}()

	deadline := func() { _ = c.SetDeadline(time.Now().Add(rtmpTimeout)) }
	deadline()
	sc := &gortmplib.ServerConn{RW: c}
	if err := sc.Initialize(); err != nil {
		return err
	}
	if err := sc.AcceptConn(); err != nil {
		return err
	}
	// The last part of the address is the key: rtmp://host/live/KEY
	key := path.Base(sc.URL.Path)
	a, isCam := s.byPub[key]
	isOut := s.OnOutput != nil && s.OnOutput.Accepts(key)
	if !sc.Publish || (!isCam && !isOut) {
		_ = sc.RejectAction()
		return errors.New("connection refused (wrong key)")
	}
	if err := sc.AcceptAction(); err != nil {
		return err
	}
	r := &gortmplib.Reader{Conn: sc}
	if err := r.Initialize(); err != nil {
		return err
	}
	read := func() error { deadline(); return r.Read() }
	if isOut {
		return s.OnOutput.Handle(r, read)
	}

	release, err := a.cam.publish("RTMP", func() Counters { return Counters{Bytes: sc.BytesReceived()} })
	if err != nil {
		return fmt.Errorf("%s: %w", a.cam.Name, err)
	}
	defer release()
	if err := remux(r, a.cam.send); err != nil {
		return fmt.Errorf("%s: %w", a.cam.Name, err)
	}
	log.Printf("%s: receiving over RTMP", a.cam.Name)
	defer log.Printf("%s: stopped receiving", a.cam.Name)
	for {
		if err := read(); err != nil {
			return nil // end of stream
		}
	}
}

// chunker collects TS packets into SRT-sized pieces.
type chunker struct {
	buf []byte
	out func([]byte)
}

func (w *chunker) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		if w.buf == nil {
			w.buf = make([]byte, 0, tsChunk)
		}
		k := min(len(p), tsChunk-len(w.buf))
		w.buf = append(w.buf, p[:k]...)
		p = p[k:]
		if len(w.buf) == tsChunk {
			w.flush()
		}
	}
	return n, nil
}

func (w *chunker) flush() {
	if len(w.buf) > 0 {
		w.out(w.buf)
		w.buf = nil
	}
}

func ticks(d time.Duration) int64 { return int64(d) * 9 / 100000 }

// paramSets are SPS/PPS (H.264) or VPS/SPS/PPS (H.265). RTMP sends them only
// once at the start. In MPEG-TS they must precede every keyframe, or an OBS
// that connects later gets no video.
type paramSets [][]byte

const keyframe = -2

// h264Kind and h265Kind return the index in paramSets, keyframe or -1.
func h264Kind(n []byte) int {
	switch n[0] & 0x1f {
	case 7:
		return 0
	case 8:
		return 1
	case 5:
		return keyframe
	}
	return -1
}

func h265Kind(n []byte) int {
	switch t := n[0] >> 1 & 0x3f; {
	case t >= 32 && t <= 34:
		return int(t) - 32
	case t >= 16 && t <= 21:
		return keyframe
	}
	return -1
}

// fix remembers new parameters and adds missing ones. It returns nil for
// packets that contain only parameters.
func (ps paramSets) fix(au [][]byte, kind func([]byte) int) [][]byte {
	has := make([]bool, len(ps))
	key, picture := false, false
	for _, n := range au {
		if len(n) == 0 {
			continue
		}
		switch k := kind(n); {
		case k >= 0:
			ps[k], has[k] = append([]byte(nil), n...), true
		case k == keyframe:
			key, picture = true, true
		default:
			picture = true
		}
	}
	if !picture {
		return nil
	}
	if !key {
		return au
	}
	var add [][]byte
	for i, p := range ps {
		if !has[i] && len(p) > 0 {
			add = append(add, p)
		}
	}
	return append(add, au...)
}

// remux repackages RTMP as MPEG-TS without re-encoding.
func remux(r *gortmplib.Reader, out func([]byte)) error {
	cw := &chunker{out: out}
	w := &mpegts.Writer{W: cw}
	var failed atomic.Bool
	done := func(err error) {
		if err != nil && !failed.Swap(true) {
			log.Printf("rtmp: remuxing failed: %v", err)
		}
		cw.flush()
	}
	for _, t := range r.Tracks() {
		tr := &mpegts.Track{}
		switch c := t.Codec.(type) {
		case *codecs.H264:
			tr.Codec = &tscodecs.H264{}
			ps := paramSets{c.SPS, c.PPS}
			r.OnDataH264(t, func(pts, dts time.Duration, au [][]byte) {
				if au = ps.fix(au, h264Kind); au != nil {
					done(w.WriteH264(tr, ticks(pts), ticks(dts), au))
				}
			})
		case *codecs.H265:
			tr.Codec = &tscodecs.H265{}
			ps := paramSets{c.VPS, c.SPS, c.PPS}
			r.OnDataH265(t, func(pts, dts time.Duration, au [][]byte) {
				if au = ps.fix(au, h265Kind); au != nil {
					done(w.WriteH265(tr, ticks(pts), ticks(dts), au))
				}
			})
		case *codecs.MPEG4Audio:
			tr.Codec = &tscodecs.MPEG4Audio{Config: *c.Config}
			r.OnDataMPEG4Audio(t, func(pts time.Duration, au []byte) { done(w.WriteMPEG4Audio(tr, ticks(pts), [][]byte{au})) })
		default:
			// Do not just skip it: gortmplib panics on tracks without a callback.
			return fmt.Errorf("format %T is not supported, only H.264, H.265 and AAC", c)
		}
		w.Tracks = append(w.Tracks, tr)
	}
	if len(w.Tracks) == 0 {
		return errors.New("no H.264, H.265 or AAC in the stream")
	}
	return w.Initialize()
}
