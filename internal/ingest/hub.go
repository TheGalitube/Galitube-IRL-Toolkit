// Package ingest receives camera video over SRT, SRTLA and RTMP, measures it
// and passes it on to OBS unchanged as MPEG-TS.
package ingest

import (
	"errors"
	"sync"
	"time"
)

var ErrBusy = errors.New("this camera is already being used by another sender")

// Counters are running totals since the connection started.
type Counters struct {
	Bytes, Delivered, Lost uint64
	RTT                    float64
	Links                  []LinkCount
}

type LinkCount struct {
	ID    uint64
	Bytes uint64
}

// Metrics is the measurement between two calls to Measure.
type Metrics struct {
	Connected bool         `json:"connected"`
	Protocol  string       `json:"protocol,omitempty"`
	Kbps      float64      `json:"kbps"`
	Loss      float64      `json:"loss"`
	RTT       float64      `json:"rtt"`
	Links     []LinkMetric `json:"links,omitempty"`
	Readers   int          `json:"readers"`
	Since     *time.Time   `json:"since,omitempty"`
}

type LinkMetric struct {
	ID   uint64  `json:"id"`
	Kbps float64 `json:"kbps"`
}

type publisher struct {
	proto string
	since time.Time
	stats func() Counters
	prev  Counters
	at    time.Time
}

type reader struct{ ch chan []byte }

// Camera connects one sender to any number of readers.
type Camera struct {
	Name string

	mu      sync.Mutex
	pub     *publisher
	readers map[*reader]struct{}
}

func NewCamera(name string) *Camera {
	return &Camera{Name: name, readers: map[*reader]struct{}{}}
}

// publish claims the camera. release frees it again.
func (c *Camera) publish(proto string, stats func() Counters) (release func(), err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pub != nil {
		return nil, ErrBusy
	}
	now := time.Now()
	p := &publisher{proto: proto, since: now, at: now, stats: stats}
	c.pub = p
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.pub == p {
			c.pub = nil
			// Disconnect readers so that OBS restarts with fresh timestamps.
			for r := range c.readers {
				delete(c.readers, r)
				close(r.ch)
			}
		}
	}, nil
}

// send distributes a piece of MPEG-TS. b must not be modified afterwards.
// A reader that is too slow loses data but never slows down the ingest.
func (c *Camera) send(b []byte) {
	c.mu.Lock()
	for r := range c.readers {
		select {
		case r.ch <- b:
		default:
		}
	}
	c.mu.Unlock()
}

func (c *Camera) subscribe() (*reader, func()) {
	r := &reader{ch: make(chan []byte, 2048)}
	c.mu.Lock()
	c.readers[r] = struct{}{}
	c.mu.Unlock()
	return r, func() {
		c.mu.Lock()
		delete(c.readers, r)
		c.mu.Unlock()
	}
}

// Measure computes rates since the last call.
func (c *Camera) Measure(now time.Time) Metrics {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := Metrics{Readers: len(c.readers)}
	p := c.pub
	if p == nil {
		return m
	}
	cur := p.stats()
	sec := now.Sub(p.at).Seconds()
	if sec <= 0 {
		sec = 1
	}
	rate := func(a, b uint64) float64 {
		if b < a {
			return 0
		}
		return float64(b-a) * 8 / 1000 / sec
	}
	since := p.since
	m.Connected, m.Protocol, m.Since, m.RTT = true, p.proto, &since, cur.RTT
	m.Kbps = rate(p.prev.Bytes, cur.Bytes)
	lost, ok := cur.Lost-p.prev.Lost, cur.Delivered-p.prev.Delivered
	if lost+ok > 0 {
		m.Loss = 100 * float64(lost) / float64(lost+ok)
	}
	old := map[uint64]uint64{}
	for _, l := range p.prev.Links {
		old[l.ID] = l.Bytes
	}
	for _, l := range cur.Links {
		m.Links = append(m.Links, LinkMetric{l.ID, rate(old[l.ID], l.Bytes)})
	}
	p.prev, p.at = cur, now
	return m
}
