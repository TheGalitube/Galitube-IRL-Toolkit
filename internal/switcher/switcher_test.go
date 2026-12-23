package switcher

import (
	"testing"
	"time"
)

var lim = Limits{LiveKbps: 1500, WeakKbps: 800, LiveLoss: 2, WeakLoss: 10,
	LiveAfter: 5 * time.Second, WeakAfter: 3 * time.Second, OfflineAfter: 3 * time.Second}

type sim struct {
	*Switcher
	now time.Time
}

func newSim() *sim { return &sim{New(lim), time.Unix(1000, 0)} }

// run feeds the same measurement for n seconds.
func (s *sim) run(n int, kbps, loss float64) State {
	for range n {
		s.now = s.now.Add(time.Second)
		s.Step(s.now, Sample{kbps, loss})
	}
	return s.State()
}

func want(t *testing.T, got, want State, why string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %s, want %s", why, got, want)
	}
}

func TestSwitching(t *testing.T) {
	s := newSim()
	want(t, s.State(), Offline, "start")
	want(t, s.run(5, 5000, 0), Offline, "good values must hold for 5 s first")
	want(t, s.run(1, 5000, 0), Live, "after 5 s")
	want(t, s.run(2, 0, 0), Live, "short gap")
	want(t, s.run(1, 5000, 0), Live, "gap is over")
	want(t, s.run(4, 0, 0), Offline, "outage")
	s.run(6, 5000, 0)
	want(t, s.run(4, 500, 0), Weak, "low bitrate")
	want(t, s.run(30, 1000, 0), Weak, "middle range is not enough for live")
	want(t, s.run(6, 2000, 0), Live, "recovered")
	want(t, s.run(30, 1000, 0), Live, "middle range keeps live")
	want(t, s.run(4, 5000, 15), Weak, "high loss")
	want(t, s.run(10, 5000, 5), Weak, "still too much loss")
	want(t, s.run(6, 5000, 0), Live, "loss gone")
}

func TestOfflineToWeakWithMediocreSignal(t *testing.T) {
	s := newSim()
	want(t, s.run(4, 1000, 0), Weak, "video is there but not good")
}

func TestFlappingDoesNotSwitch(t *testing.T) {
	s := newSim()
	s.run(6, 5000, 0)
	for range 20 {
		s.run(2, 300, 0)
		want(t, s.run(1, 5000, 0), Live, "flapping")
	}
}
