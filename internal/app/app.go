// Package app ties together ingest, switcher, OBS, multistream and alerts.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/alert"
	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/bridge"
	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/config"
	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/history"
	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/ingest"
	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/restream"
	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/switcher"
)

const (
	sampleEvery = 5 * time.Second // history
	endAfter    = 5 * time.Minute // offline for this long = stream is over
)

type Camera struct {
	Name string `json:"name"`
	Main bool   `json:"main"`
	ingest.Metrics
}

// Status is everything the dashboard shows live.
type Status struct {
	Time    int64             `json:"time"`
	State   switcher.State    `json:"state"`
	Auto    bool              `json:"auto"`
	Cameras []Camera          `json:"cameras"`
	OBS     bridge.OBS        `json:"obs"`
	Output  bool              `json:"output"`
	Targets []restream.Status `json:"targets"`
	Scenes  map[string]string `json:"scenes"`
}

type saved struct {
	Auto    bool            `json:"auto"`
	Targets map[string]bool `json:"targets"`
}

type App struct {
	Conf    config.Config
	Ingest  *ingest.Server
	Bridge  *bridge.Bridge
	Out     *restream.Restreamer
	History *history.Store
	Discord *alert.Discord

	sw   *switcher.Switcher
	main int

	mu        sync.Mutex
	saved     saved
	status    Status
	watchers  map[chan Status]struct{}
	offlineAt time.Time
	sampled   time.Time
	switching bool
	done      chan struct{}
}

func New(c config.Config) (*App, error) {
	if err := os.MkdirAll(c.Server.DataDir, 0o700); err != nil {
		return nil, err
	}
	h, err := history.Open(filepath.Join(c.Server.DataDir, "streams"), c.History.KeepDays)
	if err != nil {
		return nil, err
	}
	s := c.Switcher
	a := &App{
		Conf: c, Ingest: ingest.New(c.Cameras), Out: restream.New(c.Output),
		History: h, Discord: alert.NewDiscord(c.Alerts.DiscordWebhook),
		saved:    saved{Auto: true, Targets: map[string]bool{}},
		watchers: map[chan Status]struct{}{},
		done:     make(chan struct{}),
		sw: switcher.New(switcher.Limits{
			LiveKbps: s.LiveKbps, WeakKbps: s.WeakKbps, LiveLoss: s.LiveLoss, WeakLoss: s.WeakLoss,
			LiveAfter: s.LiveAfter.Duration, WeakAfter: s.WeakAfter.Duration, OfflineAfter: s.OfflineAfter.Duration,
		}),
	}
	for i, cam := range c.Cameras {
		if cam.Name == s.Camera {
			a.main = i
		}
	}
	a.load()

	set := bridge.Settings{
		Fallback: s.SceneOffline, Auto: a.saved.Auto,
		Managed: []string{s.SceneLive, s.SceneWeak, s.SceneOffline},
	}
	if c.StreamerBot.Enabled {
		set.StreamerBot = &bridge.StreamerBot{Address: c.StreamerBot.Address, Password: c.StreamerBot.Password}
	}
	a.Bridge = bridge.New(c.Auth.BridgeToken, set)
	a.Ingest.OnOutput = a.Out
	a.Out.OnError = func(name, msg string) {
		a.Discord.Send(fmt.Sprintf("⚠️ %s failed: %s. Retrying.", name, msg))
		a.Bridge.Event("IRL Target Failed", map[string]any{"target": name, "error": msg})
	}
	return a, nil
}

// Listen opens all ingest ports.
func (a *App) Listen() error {
	s := a.Conf.Server
	if err := a.Ingest.ListenSRT(s.SRT, s.SRTLA, s.Latency.Duration); err != nil {
		return fmt.Errorf("SRT/SRTLA: %w", err)
	}
	if s.RTMP != "" {
		if err := a.Ingest.ListenRTMP(s.RTMP); err != nil {
			return fmt.Errorf("RTMP: %w", err)
		}
	}
	return nil
}

// Run ticks once per second until ctx ends.
func (a *App) Run(ctx context.Context) {
	go a.Discord.Run(ctx)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			a.Ingest.Close()
			a.Bridge.Close()
			a.History.End()
			close(a.done)
			return
		case now := <-t.C:
			a.tick(ctx, now)
		}
	}
}

// Done is closed once Run has finished.
func (a *App) Done() <-chan struct{} { return a.done }

func (a *App) statePath() string { return filepath.Join(a.Conf.Server.DataDir, "state.json") }

func (a *App) load() {
	b, err := os.ReadFile(a.statePath())
	if err != nil {
		return
	}
	s := saved{Auto: true}
	if json.Unmarshal(b, &s) != nil {
		log.Printf("state.json is damaged and will be recreated")
		return
	}
	if s.Targets == nil {
		s.Targets = map[string]bool{}
	}
	a.saved = s
	for name, on := range s.Targets {
		_ = a.Out.SetEnabled(name, on) // the target may have been removed since
	}
}

// store saves the switches. a.mu must be held.
func (a *App) store() {
	b, _ := json.Marshal(a.saved)
	tmp := a.statePath() + ".new"
	if err := errors.Join(os.WriteFile(tmp, b, 0o600), os.Rename(tmp, a.statePath())); err != nil {
		log.Printf("switches not saved: %v", err)
	}
}

func (a *App) scene(s switcher.State) string {
	switch s {
	case switcher.Live:
		return a.Conf.Switcher.SceneLive
	case switcher.Weak:
		return a.Conf.Switcher.SceneWeak
	}
	return a.Conf.Switcher.SceneOffline
}

func (a *App) tick(ctx context.Context, now time.Time) {
	st := Status{Time: now.Unix(), OBS: a.Bridge.State(), Output: a.Out.Active(), Targets: a.Out.Status()}
	for i, c := range a.Ingest.Cameras {
		st.Cameras = append(st.Cameras, Camera{c.Name, i == a.main, c.Measure(now)})
	}
	m := st.Cameras[a.main].Metrics
	before := a.sw.State()
	state, changed := a.sw.Step(now, switcher.Sample{Kbps: m.Kbps, Loss: m.Loss})
	st.State = state
	st.Scenes = map[string]string{
		"live": a.scene(switcher.Live), "weak": a.scene(switcher.Weak), "offline": a.scene(switcher.Offline),
	}
	if changed {
		log.Printf("state: %s → %s (%.0f kbit/s, %.1f%% loss)", before, state, m.Kbps, m.Loss)
	}
	a.record(now, m, before, state, changed)

	a.mu.Lock()
	st.Auto = a.saved.Auto
	a.status = st
	for w := range a.watchers {
		select { // only the latest status matters
		case <-w:
		default:
		}
		w <- st
	}
	want := a.scene(state)
	// Compare on every tick instead of only on changes, so the scene is right
	// even if OBS connects later.
	do := st.Auto && !a.switching && st.OBS.Connected && st.OBS.Scene != want && a.managed(st.OBS.Scene)
	if do {
		a.switching = true
	}
	a.mu.Unlock()
	if do {
		go func() {
			if err := a.Bridge.SetScene(ctx, want); err != nil {
				log.Printf("switching to scene %q: %v", want, err)
			}
			a.mu.Lock()
			a.switching = false
			a.mu.Unlock()
		}()
	}
}

func (a *App) managed(scene string) bool {
	s := a.Conf.Switcher
	return scene == s.SceneLive || scene == s.SceneWeak || scene == s.SceneOffline
}

func (a *App) record(now time.Time, m ingest.Metrics, before, state switcher.State, changed bool) {
	log1 := func(p history.Point) {
		p.T = now.Unix()
		p.Kbps, p.Loss, p.RTT = math.Round(m.Kbps), math.Round(m.Loss*10)/10, math.Round(m.RTT)
		p.State = string(state)
		if err := a.History.Add(p); err != nil {
			log.Printf("history: %v", err)
		}
	}
	resumed := a.History.Active()
	if changed {
		log1(history.Point{Event: string(state)})
		args := map[string]any{"bitrate": int(m.Kbps), "loss": math.Round(m.Loss*10) / 10, "state": string(state)}
		switch state {
		case switcher.Offline:
			a.offlineAt = now
			a.Discord.Send("🔴 Connection lost.")
			a.Bridge.Event("IRL Offline", args)
		case switcher.Weak:
			a.Bridge.Event("IRL Weak", args)
		case switcher.Live:
			a.Bridge.Event("IRL Live", args)
		}
		if before == switcher.Offline {
			if resumed {
				a.Discord.Send(fmt.Sprintf("🟢 Video is back (%.1f Mbit/s).", m.Kbps/1000))
			} else {
				a.Discord.Send(fmt.Sprintf("🟢 Camera is sending (%.1f Mbit/s).", m.Kbps/1000))
			}
		}
	}
	if !a.History.Active() {
		return
	}
	if now.Sub(a.sampled) >= sampleEvery {
		a.sampled = now
		log1(history.Point{})
	}
	if state == switcher.Offline && now.Sub(a.offlineAt) >= endAfter {
		if s, ok := a.History.End(); ok {
			d := time.Duration(s.Seconds)*time.Second - endAfter
			a.Discord.Send(fmt.Sprintf("🏁 Stream ended after %s. Average %.1f Mbit/s, outages: %d.",
				d.Round(time.Minute), s.AvgKbps/1000, max(s.Outages-1, 0)))
		}
	}
}

// Status returns the latest status.
func (a *App) Status() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status
}

// Watch delivers every new status from now on.
func (a *App) Watch() (<-chan Status, func()) {
	ch := make(chan Status, 1)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.watchers[ch] = struct{}{}
	if a.status.Time != 0 {
		ch <- a.status
	}
	return ch, func() {
		a.mu.Lock()
		delete(a.watchers, ch)
		a.mu.Unlock()
	}
}

func (a *App) SetAuto(on bool) {
	a.mu.Lock()
	a.saved.Auto = on
	a.status.Auto = on
	a.store()
	a.mu.Unlock()
	a.Bridge.SetAuto(on)
}

func (a *App) SetTarget(name string, on bool) error {
	if err := a.Out.SetEnabled(name, on); err != nil {
		return err
	}
	a.mu.Lock()
	a.saved.Targets[name] = on
	a.store()
	a.mu.Unlock()
	return nil
}

// FindScene understands "live", "weak", "brb", full names and unique
// prefixes, ignoring case.
func (a *App) FindScene(q string) (string, error) {
	q = strings.TrimSpace(q)
	switch strings.ToLower(q) {
	case "":
		return "", errors.New("which scene? For example: live, weak or brb")
	case "live":
		return a.scene(switcher.Live), nil
	case "weak":
		return a.scene(switcher.Weak), nil
	case "brb", "offline":
		return a.scene(switcher.Offline), nil
	}
	var hits []string
	for _, s := range a.Bridge.State().Scenes {
		if strings.EqualFold(s, q) {
			return s, nil
		}
		if strings.HasPrefix(strings.ToLower(s), strings.ToLower(q)) {
			hits = append(hits, s)
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return "", errors.New("that scene does not exist")
	}
	return "", errors.New("that matches several scenes: " + strings.Join(hits, ", "))
}
