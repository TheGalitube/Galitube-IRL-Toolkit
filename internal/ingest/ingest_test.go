package ingest

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/url"
	"testing"
	"time"

	"github.com/bluenviron/gortmplib"
	"github.com/bluenviron/gortmplib/pkg/codecs"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"
	srt "github.com/datarhei/gosrt"

	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/config"
	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/srtla/srtlatest"
)

const (
	pubA, readA = "publish-key-aaaaaaaa", "read-key-aaaaaaaaaaa"
	pubB, readB = "publish-key-bbbbbbbb", "read-key-bbbbbbbbbbb"
	passB       = "secret passphrase"
)

func start(t *testing.T) *Server {
	t.Helper()
	s := New([]config.Camera{
		{Name: "A", PublishKey: pubA, ReadKey: readA},
		{Name: "B", PublishKey: pubB, ReadKey: readB, Passphrase: passB},
	})
	if err := s.ListenSRT("127.0.0.1:0", "127.0.0.1:0", 200*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := s.ListenRTMP("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func dialSRT(addr, id, pass string) (srt.Conn, error) {
	c := srt.DefaultConfig()
	c.StreamId, c.Passphrase = id, pass
	c.Latency = 200 * time.Millisecond
	c.ConnectionTimeout = time.Second
	return srt.Dial("srt", addr, c)
}

func mustDial(t *testing.T, addr, id, pass string) srt.Conn {
	t.Helper()
	c, err := dialSRT(addr, id, pass)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	for range 300 {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out: " + what)
}

func (c *Camera) busy() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pub != nil
}

func TestKeys(t *testing.T) {
	t.Parallel()
	s := start(t)
	addr := s.SRTAddr().String()
	for name, c := range map[string][2]string{
		"wrong key":                  {"something", ""},
		"no key":                     {"", ""},
		"missing passphrase":         {pubB, ""},
		"wrong passphrase":           {pubB, "completely wrong phrase"},
		"unknown passphrase":         {"", "completely wrong phrase"},
		"reading without passphrase": {readB, ""},
		"unexpectedly encrypted":     {pubA, passB},
	} {
		if conn, err := dialSRT(addr, c[0], c[1]); err == nil {
			conn.Close()
			t.Errorf("%s: was accepted", name)
		}
	}
	mustDial(t, addr, pubB, passB)
	waitFor(t, "B is sending", s.Cameras[1].busy)
}

func TestPassphraseAloneMayPublish(t *testing.T) {
	t.Parallel()
	s := start(t)
	mustDial(t, s.SRTAddr().String(), "", passB)
	waitFor(t, "B is sending", s.Cameras[1].busy)
	if s.Cameras[0].busy() {
		t.Fatal("wrong camera")
	}
}

// numbered writes n pieces with consecutive numbers.
func numbered(t *testing.T, c srt.Conn, from, n int) {
	b := make([]byte, tsChunk)
	for i := range n {
		binary.BigEndian.PutUint32(b, uint32(from+i))
		if _, err := c.Write(b); err != nil {
			t.Error(err)
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func readNumbers(t *testing.T, c srt.Conn, n int) (got []uint32) {
	t.Helper()
	timer := time.AfterFunc(8*time.Second, func() { c.Close() })
	defer timer.Stop()
	for len(got) < n {
		p, err := c.ReadPacket()
		if err != nil {
			break
		}
		if p.Len() != tsChunk {
			t.Fatalf("size %d", p.Len())
		}
		got = append(got, binary.BigEndian.Uint32(p.Data()))
	}
	return got
}

func TestBondedStreamSurvivesLossAndDeadLink(t *testing.T) {
	t.Parallel()
	s := start(t)
	phone, err := srtlatest.Start(s.SRTLAAddr(), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer phone.Close()
	pub := mustDial(t, phone.Addr(), pubA, "")
	phone.Links[0].Loss.Store(50) // 5 %, only now: gosrt does not retry the handshake
	obs := mustDial(t, s.SRTAddr().String(), readA, "")
	cam := s.Cameras[0]
	waitFor(t, "both connected", func() bool { return cam.busy() && cam.Measure(time.Now()).Readers == 1 })
	cam.Measure(time.Now())

	const total = 1500
	go func() {
		numbered(t, pub, 0, total/2)
		phone.Links[1].Down.Store(true) // Wi-Fi gone
		// A few extra packets, or a loss at the very end would go unnoticed.
		numbered(t, pub, total/2, total/2+100)
	}()
	got := readNumbers(t, obs, total)
	for i, v := range got {
		if v != uint32(i) {
			t.Fatalf("position %d has number %d", i, v)
		}
	}
	if len(got) != total {
		t.Fatalf("%d of %d arrived", len(got), total)
	}
	m := cam.Measure(time.Now())
	if m.Protocol != "SRTLA" || len(m.Links) != 2 || m.Kbps < 1000 || m.Loss != 0 {
		t.Fatalf("measurement %+v", m)
	}

	// A second sender must not take over the running stream.
	if c, err := dialSRT(s.SRTAddr().String(), pubA, ""); err == nil {
		defer c.Close()
		time.Sleep(100 * time.Millisecond)
		if cam.Measure(time.Now()).Protocol != "SRTLA" {
			t.Fatal("stream was taken over")
		}
	}
}

func TestReconnect(t *testing.T) {
	t.Parallel()
	s := start(t)
	addr := s.SRTAddr().String()
	cam := s.Cameras[0]
	for round := range 2 {
		obs := mustDial(t, addr, readA, "") // already waiting before the phone
		pub := mustDial(t, addr, pubA, "")
		waitFor(t, "verbunden", func() bool { return cam.busy() && cam.Measure(time.Now()).Readers == 1 })
		go numbered(t, pub, 0, 50)
		if got := readNumbers(t, obs, 50); len(got) != 50 {
			t.Fatalf("round %d: %d packets", round, len(got))
		}
		pub.Close()
		waitFor(t, "all disconnected", func() bool { return !cam.busy() && cam.Measure(time.Now()).Readers == 0 })
	}
}

func TestMeasureLoss(t *testing.T) {
	t.Parallel()
	c := NewCamera("x")
	cnt := Counters{}
	release, _ := c.publish("SRT", func() Counters { return cnt })
	if _, err := c.publish("SRT", nil); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	t0 := time.Now()
	c.Measure(t0)
	cnt = Counters{Bytes: 125000, Delivered: 90, Lost: 10}
	m := c.Measure(t0.Add(time.Second))
	if m.Kbps != 1000 || m.Loss != 10 {
		t.Fatalf("%+v", m)
	}
	if m = c.Measure(t0.Add(2 * time.Second)); m.Kbps != 0 || m.Loss != 0 || !m.Connected {
		t.Fatalf("stalled stream: %+v", m)
	}
	release()
	if c.Measure(t0.Add(3 * time.Second)).Connected {
		t.Fatal("still connected")
	}
}

var (
	sps = []byte{0x67, 0x42, 0xc0, 0x28, 0xd9, 0x00, 0x78, 0x02, 0x27, 0xe5, 0x84, 0x00, 0x00, 0x03, 0x00, 0x04, 0x00, 0x00, 0x03, 0x00, 0xf0, 0x3c, 0x60, 0xc9, 0x20}
	pps = []byte{0x68, 0xcb, 0x83, 0xcb, 0x20}
)

func TestRTMPBecomesTS(t *testing.T) {
	t.Parallel()
	s := start(t)
	r, leave := s.Cameras[0].subscribe()
	defer leave()

	for _, bad := range []string{"wrong", readA} {
		u, _ := url.Parse("rtmp://" + s.RTMPAddr().String() + "/live#" + bad)
		c := &gortmplib.Client{URL: u, Publish: true}
		if c.Initialize(context.Background()) == nil {
			c.Close()
			t.Fatalf("key %q accepted", bad)
		}
	}
	u, _ := url.Parse("rtmp://" + s.RTMPAddr().String() + "/live#" + pubA)
	c := &gortmplib.Client{URL: u, Publish: true}
	if err := c.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	v := &gortmplib.Track{Codec: &codecs.H264{SPS: sps, PPS: pps}}
	a := &gortmplib.Track{Codec: &codecs.MPEG4Audio{Config: &mpeg4audio.AudioSpecificConfig{Type: 2, SampleRate: 48000, ChannelConfig: 2, ChannelCount: 2}}}
	w := &gortmplib.Writer{Conn: c, Tracks: []*gortmplib.Track{v, a}}
	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}
	go func() {
		for i := range 200 {
			pts := time.Duration(i) * 20 * time.Millisecond
			nal := []byte{0x41, 1, 2, 3}
			if i%25 == 0 {
				nal = []byte{0x65, 1, 2, 3} // keyframe without SPS/PPS, as usual with RTMP
			}
			w.WriteH264(v, pts, pts, [][]byte{nal})
			w.WriteMPEG4Audio(a, pts, []byte{0x21, 0x10, 4, 5})
			time.Sleep(time.Millisecond)
		}
		c.Close()
	}()
	var ts bytes.Buffer
	for b := range r.ch {
		if len(b)%188 != 0 || len(b) > tsChunk {
			t.Fatalf("piece of %d bytes", len(b))
		}
		ts.Write(b)
	}
	tr := &mpegts.Reader{R: &ts}
	if err := tr.Initialize(); err != nil {
		t.Fatal(err)
	}
	var frames, keysWithSPS, audio int
	for _, tk := range tr.Tracks() {
		switch tk.Codec.(type) {
		case *mpegts.CodecH264:
			tr.OnDataH264(tk, func(_, _ int64, au [][]byte) error {
				frames++
				hasSPS, hasIDR := false, false
				for _, n := range au {
					hasSPS = hasSPS || bytes.Equal(n, sps)
					hasIDR = hasIDR || n[0]&0x1f == 5
				}
				if hasIDR && hasSPS {
					keysWithSPS++
				}
				return nil
			})
		case *mpegts.CodecMPEG4Audio:
			tr.OnDataMPEG4Audio(tk, func(_ int64, aus [][]byte) error { audio += len(aus); return nil })
		}
	}
	for {
		if err := tr.Read(); err != nil {
			if !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
			break
		}
	}
	if frames < 195 || audio < 195 || keysWithSPS != 8 {
		t.Fatalf("frames %d, audio %d, keyframes with SPS %d", frames, audio, keysWithSPS)
	}
}

func TestUnsupportedRTMPCodecIsRefused(t *testing.T) {
	t.Parallel()
	s := start(t)
	u, _ := url.Parse("rtmp://" + s.RTMPAddr().String() + "/live#" + pubA)
	c := &gortmplib.Client{URL: u, Publish: true}
	if err := c.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	a := &gortmplib.Track{Codec: &codecs.MPEG1Audio{}}
	w := &gortmplib.Writer{Conn: c, Tracks: []*gortmplib.Track{a}}
	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}
	// Valid MP3 header: 128 kbit/s, 44.1 kHz, 417 bytes.
	frame := append([]byte{0xff, 0xfb, 0x90, 0x00}, make([]byte, 413)...)
	for i := range 200 {
		if w.WriteMPEG1Audio(a, time.Duration(i)*26*time.Millisecond, frame) != nil {
			break
		}
	}
	w.Wait() // the server disconnects
	if s.Cameras[0].busy() {
		t.Fatal("camera stayed claimed")
	}
}
