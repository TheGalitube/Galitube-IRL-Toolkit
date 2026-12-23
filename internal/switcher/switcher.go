// Package switcher decides from measurements whether the stream is live, weak
// or offline. It knows nothing about the network or OBS.
package switcher

import "time"

type State string

const (
	Offline State = "offline"
	Weak    State = "weak"
	Live    State = "live"
)

type Limits struct {
	LiveKbps, WeakKbps                 float64
	LiveLoss, WeakLoss                 float64 // percent
	LiveAfter, WeakAfter, OfflineAfter time.Duration
}

// Sample is the measurement since the last call to Step.
type Sample struct {
	Kbps float64
	Loss float64 // percent of packets lost for good
}

type Switcher struct {
	lim   Limits
	state State
	// Since when a condition has held without a break. Zero = does not hold.
	noData, bad, good, notGood time.Time
}

func New(l Limits) *Switcher { return &Switcher{lim: l, state: Offline} }

func (s *Switcher) State() State { return s.state }

// Step processes a measurement and reports whether the state changed.
func (s *Switcher) Step(now time.Time, m Sample) (State, bool) {
	none := m.Kbps <= 0
	good := !none && m.Kbps > s.lim.LiveKbps && m.Loss < s.lim.LiveLoss
	bad := !none && (m.Kbps < s.lim.WeakKbps || m.Loss >= s.lim.WeakLoss)

	held := func(since *time.Time, cond bool, d time.Duration) bool {
		if !cond {
			*since = time.Time{}
			return false
		}
		if since.IsZero() {
			*since = now
		}
		return now.Sub(*since) >= d
	}
	isOffline := held(&s.noData, none, s.lim.OfflineAfter)
	isBad := held(&s.bad, bad, s.lim.WeakAfter)
	isGood := held(&s.good, good, s.lim.LiveAfter)
	// Mediocre values keep a running stream live, but after an outage they
	// are only good enough for "weak".
	isPresent := held(&s.notGood, !none && !good, s.lim.WeakAfter)

	next := s.state
	switch {
	case isOffline:
		next = Offline
	case isBad:
		next = Weak
	case isGood:
		next = Live
	case isPresent && s.state == Offline:
		next = Weak
	}
	changed := next != s.state
	s.state = next
	return next, changed
}
