package restream

import (
	"context"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortmplib"
	"github.com/bluenviron/gortmplib/pkg/codecs"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"

	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/config"
	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/ingest"
)

var (
	sps = []byte{0x67, 0x42, 0xc0, 0x28, 0xd9, 0x00, 0x78, 0x02, 0x27, 0xe5, 0x84, 0x00, 0x00, 0x03, 0x00, 0x04, 0x00, 0x00, 0x03, 0x00, 0xf0, 0x3c, 0x60, 0xc9, 0x20}
	pps = []byte{0x68, 0xcb, 0x83, 0xcb, 0x20}
)

// platform plays Twitch and friends.
type platform struct {
	ln     net.Listener
	mu     sync.Mutex
	conns  []net.Conn
	frames atomic.Int64
	first  atomic.Bool // first frame was a keyframe
	path   atomic.Value
}

func newPlatform(t *testing.T, addr string) *platform {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	p := &platform{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			p.conns = append(p.conns, c)
			p.mu.Unlock()
			go p.serve(c)
		}
	}()
	t.Cleanup(p.stop)
	return p
}

func (p *platform) stop() {
	p.ln.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		c.Close()
	}
}

func (p *platform) serve(c net.Conn) {
	defer c.Close()
	sc := &gortmplib.ServerConn{RW: c}
	if sc.Initialize() != nil || sc.AcceptConn() != nil {
		return
	}
	p.path.Store(sc.URL.Path)
	r := &gortmplib.Reader{Conn: sc}
	if r.Initialize() != nil {
		return
	}
	n := 0
	for _, t := range r.Tracks() {
		if _, ok := t.Codec.(*codecs.H264); ok {
			r.OnDataH264(t, func(_, _ time.Duration, au [][]byte) {
				if hasNAL(au, func(b byte) bool { return b&0x1f == 7 || b&0x1f == 8 }) && len(au) == 2 {
					return // parameters only
				}
				if n++; n == 1 {
					p.first.Store(hasNAL(au, func(b byte) bool { return b&0x1f == 5 }))
				}
				p.frames.Add(1)
			})
		} else {
			r.OnDataMPEG4Audio(t, func(time.Duration, []byte) {})
		}
	}
	for r.Read() == nil {
	}
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	for range 1000 {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out: " + what)
}

func TestOneBrokenTargetDoesNotHurtOthers(t *testing.T) {
	minBackoff = 50 * time.Millisecond
	good, bad := newPlatform(t, "127.0.0.1:0"), newPlatform(t, "127.0.0.1:0")
	badAddr := bad.ln.Addr().String()
	r := New(config.Output{Key: "output-key-1234567", Targets: []config.Target{
		{Name: "good", URL: "rtmp://" + good.ln.Addr().String() + "/app", Key: "live_secret?x=1", Enabled: true},
		{Name: "bad", URL: "rtmp://" + badAddr + "/app", Key: "also_secret", Enabled: true},
		{Name: "empty", URL: "rtmp://" + badAddr + "/app"},
	}})
	var reports atomic.Int32
	r.OnError = func(name, msg string) {
		if name != "bad" || strings.Contains(msg, "secret") {
			t.Errorf("report %s: %s", name, msg)
		}
		reports.Add(1)
	}
	if r.SetEnabled("empty", true) == nil {
		t.Fatal("target without key enabled")
	}

	srv := ingest.New(nil)
	srv.OnOutput = r
	if err := srv.ListenRTMP("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// OBS: sped up, 20 ms of stream time every 4 ms.
	u, _ := url.Parse("rtmp://" + srv.RTMPAddr().String() + "/out#output-key-1234567")
	obs := &gortmplib.Client{URL: u, Publish: true}
	if err := obs.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	v := &gortmplib.Track{Codec: &codecs.H264{SPS: sps, PPS: pps}}
	a := &gortmplib.Track{Codec: &codecs.MPEG4Audio{Config: &mpeg4audio.AudioSpecificConfig{Type: 2, SampleRate: 48000, ChannelConfig: 2, ChannelCount: 2}}}
	w := &gortmplib.Writer{Conn: obs, Tracks: []*gortmplib.Track{v, a}}
	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for i := 0; ; i++ {
			select {
			case <-stop:
				obs.Close()
				return
			case <-time.After(4 * time.Millisecond):
			}
			nal := []byte{0x41, 1, 2, 3}
			if i%25 == 0 {
				nal = []byte{0x65, 1, 2, 3}
			}
			pts := time.Duration(i) * 20 * time.Millisecond
			w.WriteH264(v, pts, pts, [][]byte{nal})
			w.WriteMPEG4Audio(a, pts, []byte{0x21, 0x10, 4, 5})
		}
	}()
	waitFor(t, "both targets", func() bool { return good.frames.Load() > 50 && bad.frames.Load() > 50 })
	if !good.first.Load() || good.path.Load() != "/app/live_secret" {
		t.Fatalf("keyframe %v, path %v", good.first.Load(), good.path.Load())
	}

	bad.stop()
	waitFor(t, "failure detected", func() bool { return r.Status()[1].State == Failed })
	n := good.frames.Load()
	waitFor(t, "good target keeps going", func() bool { return good.frames.Load() > n+100 })
	if s := r.Status(); s[0].State != Sending || reports.Load() != 1 {
		t.Fatalf("%+v, reports %d", s, reports.Load())
	}

	back := newPlatform(t, badAddr)
	waitFor(t, "target comes back", func() bool { return back.frames.Load() > 20 })
	if !back.first.Load() {
		t.Fatal("restart without keyframe")
	}

	r.SetEnabled("good", false)
	time.Sleep(100 * time.Millisecond)
	n = good.frames.Load()
	time.Sleep(200 * time.Millisecond)
	if good.frames.Load() != n || r.Status()[0].State != Off {
		t.Fatal("disabled target keeps sending")
	}
	r.SetEnabled("good", true)
	waitFor(t, "on again", func() bool { return good.frames.Load() > n+20 })
	close(stop)
	<-stopped
	waitFor(t, "Ende", func() bool { return !r.Active() && r.Status()[0].State == Waiting })
}

func TestSlowTargetSkipsToKeyframe(t *testing.T) {
	tg := &target{queue: make(chan unit, 3)}
	for i := range 5 {
		tg.push(unit{pts: time.Duration(i)})
	}
	if len(tg.queue) != 0 || !tg.skip {
		t.Fatal("overflow not detected", len(tg.queue))
	}
	tg.push(unit{})
	tg.push(unit{key: true})
	tg.push(unit{})
	if len(tg.queue) != 2 {
		t.Fatal(len(tg.queue))
	}
}
