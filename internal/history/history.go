// Package history writes one text file with measurements per stream.
package history

import (
	"bufio"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	flushEvery = 30 * time.Second // easy on the SD card
	layout     = "2006-01-02_15-04-05"
)

// Point is one line, either a measurement or an event.
type Point struct {
	T     int64   `json:"t"` // Unix seconds
	Kbps  float64 `json:"k"`
	Loss  float64 `json:"l"`
	RTT   float64 `json:"r"`
	State string  `json:"s,omitempty"`
	Event string  `json:"e,omitempty"`
}

type Summary struct {
	ID       string  `json:"id"`
	Start    int64   `json:"start"`
	Seconds  int64   `json:"seconds"`
	AvgKbps  float64 `json:"avg_kbps"`
	Outages  int     `json:"outages"`
	Finished bool    `json:"finished"`
}

type Store struct {
	dir  string
	keep time.Duration

	mu    sync.Mutex
	f     *os.File
	w     *bufio.Writer
	id    string
	flush time.Time
}

func Open(dir string, keepDays int) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, keep: time.Duration(keepDays) * 24 * time.Hour}
	s.prune(time.Now())
	return s, nil
}

var validID = regexp.MustCompile(`^\d{4}-\d\d-\d\d_\d\d-\d\d-\d\d$`)

func (s *Store) path(id string) string { return filepath.Join(s.dir, id+".jsonl") }

func (s *Store) prune(now time.Time) {
	for _, id := range s.ids() {
		if t, err := time.ParseInLocation(layout, id, time.Local); err == nil && now.Sub(t) > s.keep {
			if err := os.Remove(s.path(id)); err != nil {
				log.Printf("history: %v", err)
			}
		}
	}
}

// ids lists only files that this package created itself.
func (s *Store) ids() (out []string) {
	es, _ := os.ReadDir(s.dir)
	for _, e := range es {
		if id, ok := strings.CutSuffix(e.Name(), ".jsonl"); ok && validID.MatchString(id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// Add appends a point and starts a new stream if needed.
func (s *Store) Add(p Point) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Unix(p.T, 0)
	if s.f == nil {
		s.prune(now)
		id := now.Format(layout)
		f, err := os.OpenFile(s.path(id), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		s.f, s.w, s.id, s.flush = f, bufio.NewWriterSize(f, 16<<10), id, now
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if _, err := s.w.Write(append(b, '\n')); err != nil {
		return err
	}
	if p.Event != "" || now.Sub(s.flush) >= flushEvery {
		s.flush = now
		return s.w.Flush()
	}
	return nil
}

func (s *Store) Active() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.f != nil
}

// End closes the current stream.
func (s *Store) End() (Summary, bool) {
	s.mu.Lock()
	if s.f == nil {
		s.mu.Unlock()
		return Summary{}, false
	}
	id := s.id
	if err := errors.Join(s.w.Flush(), s.f.Close()); err != nil {
		log.Printf("history: %v", err)
	}
	s.f, s.w, s.id = nil, nil, ""
	s.mu.Unlock()
	sum, _, err := s.Read(id)
	return sum, err == nil
}

var ErrNotFound = errors.New("this stream does not exist")

// Read loads a stream. A half-written last line (power failure) is
// skipped.
func (s *Store) Read(id string) (Summary, []Point, error) {
	if !validID.MatchString(id) {
		return Summary{}, nil, ErrNotFound
	}
	s.mu.Lock()
	active := s.id == id
	if active {
		_ = s.w.Flush()
	}
	s.mu.Unlock()
	f, err := os.Open(s.path(id))
	if err != nil {
		return Summary{}, nil, ErrNotFound
	}
	defer f.Close()
	sum := Summary{ID: id, Finished: !active}
	var pts []Point
	var total float64
	var n int
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var p Point
		if json.Unmarshal(sc.Bytes(), &p) != nil {
			continue
		}
		pts = append(pts, p)
		switch {
		case p.Event == "offline":
			sum.Outages++
		case p.Event == "" && p.Kbps > 0:
			total += p.Kbps
			n++
		}
	}
	if len(pts) > 0 {
		sum.Start = pts[0].T
		sum.Seconds = pts[len(pts)-1].T - pts[0].T
	}
	if n > 0 {
		sum.AvgKbps = total / float64(n)
	}
	return sum, pts, sc.Err()
}

// List returns the latest streams, newest first.
func (s *Store) List(limit int) []Summary {
	ids := s.ids()
	slices.Reverse(ids)
	out := []Summary{}
	for _, id := range ids[:min(limit, len(ids))] {
		if sum, _, err := s.Read(id); err == nil {
			out = append(out, sum)
		}
	}
	return out
}
