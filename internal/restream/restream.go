// Package restream sends the finished stream from OBS to several platforms
// without re-encoding.
package restream

import (
	"context"
	"crypto/subtle"
	"errors"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/gortmplib"
	"github.com/bluenviron/gortmplib/pkg/codecs"

	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/config"
)

type State string

const (
	Off        State = "off"
	Waiting    State = "waiting"
	Connecting State = "connecting"
	Sending    State = "sending"
	Failed     State = "failed"
)

type Status struct {
	Name    string  `json:"name"`
	Enabled bool    `json:"enabled"`
	State   State   `json:"state"`
	Error   string  `json:"error,omitempty"`
	Kbps    float64 `json:"kbps"`
}

const queueLen = 600 // roughly 5 s of video and audio

var (
	minBackoff  = 2 * time.Second
	maxBackoff  = 30 * time.Second
	dialTimeout = 10 * time.Second
)

// unit is one video frame or audio packet.
type unit struct {
	track    *gortmplib.Track
	pts, dts time.Duration
	data     [][]byte
	key      bool
}

type target struct {
	conf config.Target

	mu      sync.Mutex
	enabled bool
	state   State
	err     string
	sent    uint64
	prev    uint64
	at      time.Time
	cancel  context.CancelFunc
	queue   chan unit
	skip    bool // after an overflow, drop until the next keyframe
}

type Restreamer struct {
	key     string
	targets []*target
	// OnError reports the start of a failure, not every attempt.
	OnError func(name, msg string)

	mu     sync.Mutex
	tracks []*gortmplib.Track // nil while OBS is not sending
	ctx    context.Context
	wg     *sync.WaitGroup
}

func New(o config.Output) *Restreamer {
	r := &Restreamer{key: o.Key, OnError: func(string, string) {}}
	for _, t := range o.Targets {
		st := Off
		if t.Enabled {
			st = Waiting
		}
		r.targets = append(r.targets, &target{conf: t, enabled: t.Enabled, state: st, at: time.Now()})
	}
	return r
}

func (r *Restreamer) Accepts(key string) bool {
	return subtle.ConstantTimeCompare([]byte(key), []byte(r.key)) == 1
}

func (r *Restreamer) Active() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tracks != nil
}

func (r *Restreamer) Status() []Status {
	out := []Status{}
	now := time.Now()
	for _, t := range r.targets {
		t.mu.Lock()
		s := Status{Name: t.conf.Name, Enabled: t.enabled, State: t.state, Error: t.err}
		if d := now.Sub(t.at).Seconds(); d > 0 && t.sent >= t.prev {
			s.Kbps = float64(t.sent-t.prev) * 8 / 1000 / d
		}
		t.prev, t.at = t.sent, now
		t.mu.Unlock()
		out = append(out, s)
	}
	return out
}

var ErrUnknown = errors.New("this target does not exist")

// SetEnabled turns a target on or off, even during a stream.
func (r *Restreamer) SetEnabled(name string, on bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.targets {
		if t.conf.Name != name {
			continue
		}
		if on && t.conf.Key == "" {
			return errors.New("the configuration has no stream key for " + name)
		}
		t.mu.Lock()
		changed := t.enabled != on
		t.enabled = on
		if changed && !on {
			if t.cancel != nil {
				t.cancel()
			}
			t.queue, t.cancel, t.state, t.err = nil, nil, Off, ""
		}
		if changed && on {
			t.state = Waiting
		}
		t.mu.Unlock()
		if changed && on && r.tracks != nil {
			r.launch(t)
		}
		return nil
	}
	return ErrUnknown
}

// launch starts a target. r.mu must be held.
func (r *Restreamer) launch(t *target) {
	ctx, cancel := context.WithCancel(r.ctx)
	q := make(chan unit, queueLen)
	t.mu.Lock()
	t.queue, t.cancel, t.skip = q, cancel, true
	t.mu.Unlock()
	tracks := r.tracks
	r.wg.Go(func() { defer cancel(); r.run(ctx, t, q, tracks) })
}

// Handle reads the stream from OBS until it ends.
func (r *Restreamer) Handle(in *gortmplib.Reader, read func() error) error {
	r.mu.Lock()
	if r.tracks != nil {
		r.mu.Unlock()
		return errors.New("OBS is already sending")
	}
	var tracks []*gortmplib.Track
	for _, tr := range in.Tracks() {
		tr := tr
		switch tr.Codec.(type) {
		case *codecs.H264:
			in.OnDataH264(tr, func(pts, dts time.Duration, au [][]byte) {
				r.send(unit{tr, pts, dts, au, hasNAL(au, func(b byte) bool { return b&0x1f == 5 })})
			})
		case *codecs.H265:
			in.OnDataH265(tr, func(pts, dts time.Duration, au [][]byte) {
				r.send(unit{tr, pts, dts, au, hasNAL(au, func(b byte) bool { t := b >> 1 & 0x3f; return t >= 16 && t <= 21 })})
			})
		case *codecs.MPEG4Audio:
			in.OnDataMPEG4Audio(tr, func(pts time.Duration, au []byte) {
				r.send(unit{track: tr, pts: pts, dts: pts, data: [][]byte{au}})
			})
		default:
			// Do not just skip it: gortmplib panics on tracks without a callback.
			r.mu.Unlock()
			return errors.New("OBS must send H.264 or H.265 with AAC audio")
		}
		tracks = append(tracks, tr)
	}
	if len(tracks) == 0 {
		r.mu.Unlock()
		return errors.New("the stream from OBS has neither video nor audio")
	}
	ctx, cancel := context.WithCancel(context.Background())
	wg := &sync.WaitGroup{}
	r.tracks, r.ctx, r.wg = tracks, ctx, wg
	for _, t := range r.targets {
		t.mu.Lock()
		on := t.enabled
		t.mu.Unlock()
		if on {
			r.launch(t)
		}
	}
	r.mu.Unlock()
	log.Printf("multistream: OBS is sending")

	defer func() {
		cancel()
		r.mu.Lock()
		r.tracks = nil
		for _, t := range r.targets {
			t.mu.Lock()
			t.queue, t.cancel, t.err = nil, nil, ""
			if t.enabled {
				t.state = Waiting
			}
			t.mu.Unlock()
		}
		r.mu.Unlock()
		wg.Wait()
		log.Printf("multistream: OBS stopped")
	}()
	for {
		if err := read(); err != nil {
			return nil // end of stream
		}
	}
}

func hasNAL(au [][]byte, is func(byte) bool) bool {
	for _, n := range au {
		if len(n) > 0 && is(n[0]) {
			return true
		}
	}
	return false
}

func (r *Restreamer) send(u unit) {
	for _, t := range r.targets {
		t.push(u)
	}
}

// push never blocks. A target that is too slow skips frames until the next
// keyframe, the other targets do not notice.
func (t *target) push(u unit) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.queue == nil {
		return
	}
	if t.skip {
		if !u.key {
			return
		}
		t.skip = false
	}
	select {
	case t.queue <- u:
	default:
		for len(t.queue) > 0 {
			select {
			case <-t.queue:
			default:
			}
		}
		t.skip = true
	}
}

func (r *Restreamer) run(ctx context.Context, t *target, q chan unit, tracks []*gortmplib.Track) {
	set := func(s State, msg string) {
		t.mu.Lock()
		defer t.mu.Unlock()
		if ctx.Err() == nil {
			t.state, t.err = s, msg
		}
	}
	wait, reported := minBackoff, false
	for ctx.Err() == nil {
		if !reported {
			set(Connecting, "")
		}
		began := time.Now()
		err := r.session(ctx, t, q, tracks, func() {
			set(Sending, "")
			log.Printf("multistream: %s connected", t.conf.Name)
		})
		if ctx.Err() != nil {
			return
		}
		if time.Since(began) > time.Minute {
			wait, reported = minBackoff, false
		}
		msg := t.clean(err)
		set(Failed, msg)
		log.Printf("multistream: %s failed: %s", t.conf.Name, msg)
		if !reported {
			reported = true
			r.OnError(t.conf.Name, msg)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, maxBackoff)
	}
}

// clean removes the stream key from error texts.
func (t *target) clean(err error) string {
	return strings.ReplaceAll(err.Error(), t.conf.Key, "•••")
}

func (r *Restreamer) session(ctx context.Context, t *target, q chan unit, tracks []*gortmplib.Track, up func()) error {
	u, err := url.Parse(t.conf.URL)
	if err != nil {
		return err
	}
	u.Fragment = t.conf.Key // this is where gortmplib expects the stream key
	c := &gortmplib.Client{URL: u, Publish: true}
	dctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	if err := c.Initialize(dctx); err != nil {
		return err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, c.Close)
	defer stop()

	conn := c.NetConn()
	_ = conn.SetReadDeadline(time.Time{})
	_ = conn.SetWriteDeadline(time.Now().Add(dialTimeout))
	w := &gortmplib.Writer{Conn: c, Tracks: tracks}
	if err := w.Initialize(); err != nil {
		return err
	}
	closed := make(chan error, 1)
	go func() { closed <- w.Wait() }()

	// Drop what piled up while waiting, start with a keyframe.
	t.mu.Lock()
	for len(q) > 0 {
		<-q
	}
	t.skip = true
	base := t.sent
	t.mu.Unlock()

	var offset time.Duration
	first := true
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-closed:
			if err == nil {
				err = errors.New("connection closed by the target")
			}
			return err
		case x := <-q:
			if first {
				first, offset = false, x.dts
				up()
			}
			pts, dts := x.pts-offset, x.dts-offset
			if dts < 0 {
				continue // audio from before the first frame
			}
			_ = conn.SetWriteDeadline(time.Now().Add(dialTimeout))
			switch x.track.Codec.(type) {
			case *codecs.H264:
				err = w.WriteH264(x.track, pts, dts, x.data)
			case *codecs.H265:
				err = w.WriteH265(x.track, pts, dts, x.data)
			case *codecs.MPEG4Audio:
				err = w.WriteMPEG4Audio(x.track, pts, x.data[0])
			}
			if err != nil {
				return err
			}
			t.mu.Lock()
			t.sent = base + c.BytesSent()
			t.mu.Unlock()
		}
	}
}
