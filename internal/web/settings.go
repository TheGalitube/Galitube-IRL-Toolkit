package web

import (
	"crypto/sha256"
	"errors"
	"net/http"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/config"
)

// Settings is what the dashboard can change. Secrets go in only: the server
// reports whether one is set but never returns it. nil keeps it, "" removes it.
type Settings struct {
	PublicURL  string  `json:"public_url"`
	MediaHost  string  `json:"media_host"`
	Domain     string  `json:"domain"`
	PublicHTTP bool    `json:"public_http"`
	Latency    float64 `json:"latency"` // seconds
	KeepDays   int     `json:"keep_days"`

	Cameras  []CameraSettings `json:"cameras"`
	Switcher SwitcherSettings `json:"switcher"`
	Targets  []TargetSettings `json:"targets"`

	StreamerBot BotSettings `json:"streamerbot"`
	Discord     *string     `json:"discord,omitempty"`
	DiscordSet  bool        `json:"discord_set"`
}

type CameraSettings struct {
	Was        string `json:"was"` // name before editing, empty for a new one
	Name       string `json:"name"`
	Passphrase string `json:"passphrase"`
	NewKeys    bool   `json:"new_keys,omitempty"`
}

type SwitcherSettings struct {
	Camera       string  `json:"camera"`
	SceneLive    string  `json:"scene_live"`
	SceneWeak    string  `json:"scene_weak"`
	SceneOffline string  `json:"scene_offline"`
	LiveKbps     float64 `json:"live_kbps"`
	WeakKbps     float64 `json:"weak_kbps"`
	LiveLoss     float64 `json:"live_loss"`
	WeakLoss     float64 `json:"weak_loss"`
	LiveAfter    float64 `json:"live_after"` // seconds
	WeakAfter    float64 `json:"weak_after"`
	OfflineAfter float64 `json:"offline_after"`
}

type TargetSettings struct {
	Was    string  `json:"was"`
	Name   string  `json:"name"`
	URL    string  `json:"url"`
	Key    *string `json:"key,omitempty"`
	KeySet bool    `json:"key_set"`
}

type BotSettings struct {
	Enabled     bool    `json:"enabled"`
	Address     string  `json:"address"`
	Password    *string `json:"password,omitempty"`
	PasswordSet bool    `json:"password_set"`
}

func (w *Web) settings(rw http.ResponseWriter, _ *http.Request) {
	c := w.app.Conf
	sw := c.Switcher
	s := Settings{
		PublicURL: c.Server.PublicURL, MediaHost: c.Server.MediaHost, Domain: c.Server.Domain, PublicHTTP: c.Server.PublicHTTP,
		Latency: c.Server.Latency.Seconds(), KeepDays: c.History.KeepDays,
		Cameras: []CameraSettings{}, Targets: []TargetSettings{},
		Switcher: SwitcherSettings{
			Camera: sw.Camera, SceneLive: sw.SceneLive, SceneWeak: sw.SceneWeak, SceneOffline: sw.SceneOffline,
			LiveKbps: sw.LiveKbps, WeakKbps: sw.WeakKbps, LiveLoss: sw.LiveLoss, WeakLoss: sw.WeakLoss,
			LiveAfter: sw.LiveAfter.Seconds(), WeakAfter: sw.WeakAfter.Seconds(), OfflineAfter: sw.OfflineAfter.Seconds(),
		},
		StreamerBot: BotSettings{Enabled: c.StreamerBot.Enabled, Address: c.StreamerBot.Address, PasswordSet: c.StreamerBot.Password != ""},
		DiscordSet:  c.Alerts.DiscordWebhook != "",
	}
	for _, cam := range c.Cameras {
		s.Cameras = append(s.Cameras, CameraSettings{Was: cam.Name, Name: cam.Name, Passphrase: cam.Passphrase})
	}
	for _, t := range c.Output.Targets {
		s.Targets = append(s.Targets, TargetSettings{Was: t.Name, Name: t.Name, URL: t.URL, KeySet: t.Key != ""})
	}
	rw.Header().Set("Cache-Control", "no-store")
	reply(rw, s)
}

func (w *Web) saveSettings(rw http.ResponseWriter, r *http.Request) {
	if s, ok := body[Settings](rw, r); ok {
		done(rw, w.update(s.apply))
	}
}

func (s Settings) apply(c *config.Config) error {
	seconds := func(v float64) config.Duration {
		return config.Duration{Duration: time.Duration(min(max(v, 0), 3600) * float64(time.Second))}
	}
	secret := func(dst *string, v *string) {
		if v != nil {
			*dst = strings.TrimSpace(*v)
		}
	}
	c.Server.PublicURL = strings.TrimSpace(s.PublicURL)
	c.Server.MediaHost = strings.TrimSpace(s.MediaHost)
	c.Server.Domain = strings.TrimSpace(s.Domain)
	c.Server.PublicHTTP = s.PublicHTTP
	c.Server.Latency = seconds(s.Latency)
	c.History.KeepDays = s.KeepDays

	cams := map[string]config.Camera{}
	for _, cam := range c.Cameras {
		cams[cam.Name] = cam
	}
	c.Cameras = nil
	for _, in := range s.Cameras {
		cam, known := cams[in.Was]
		if !known || in.NewKeys {
			cam = config.NewCamera("")
		}
		cam.Name, cam.Passphrase = strings.TrimSpace(in.Name), in.Passphrase
		c.Cameras = append(c.Cameras, cam)
	}

	sw := s.Switcher
	c.Switcher = config.Switcher{
		Camera: sw.Camera, SceneLive: sw.SceneLive, SceneWeak: sw.SceneWeak, SceneOffline: sw.SceneOffline,
		LiveKbps: sw.LiveKbps, WeakKbps: sw.WeakKbps, LiveLoss: sw.LiveLoss, WeakLoss: sw.WeakLoss,
		LiveAfter: seconds(sw.LiveAfter), WeakAfter: seconds(sw.WeakAfter), OfflineAfter: seconds(sw.OfflineAfter),
	}

	targets := map[string]config.Target{}
	for _, t := range c.Output.Targets {
		targets[t.Name] = t
	}
	c.Output.Targets = nil
	for _, in := range s.Targets {
		t := targets[in.Was]
		t.Name, t.URL = strings.TrimSpace(in.Name), strings.TrimSpace(in.URL)
		secret(&t.Key, in.Key)
		if t.Key == "" {
			t.Enabled = false
		}
		c.Output.Targets = append(c.Output.Targets, t)
	}

	c.StreamerBot.Enabled = s.StreamerBot.Enabled
	c.StreamerBot.Address = strings.TrimSpace(s.StreamerBot.Address)
	secret(&c.StreamerBot.Password, s.StreamerBot.Password)
	secret(&c.Alerts.DiscordWebhook, s.Discord)
	return nil
}

// password changes the dashboard password and logs out all other devices.
func (w *Web) password(rw http.ResponseWriter, r *http.Request) {
	in, ok := body[struct{ Old, New string }](rw, r)
	if !ok || !w.checkPassword(rw, r, in.Old) {
		return
	}
	if len(in.New) < 10 || len(in.New) > 72 {
		fail(rw, http.StatusConflict, errors.New("the password needs 10 to 72 characters"))
		return
	}
	h, err := bcrypt.GenerateFromPassword([]byte(in.New), bcrypt.DefaultCost)
	if err == nil {
		err = w.update(func(c *config.Config) error { c.Auth.PasswordHash = string(h); return nil })
	}
	if ck, cerr := r.Cookie(cookie); err == nil && cerr == nil {
		own := sha256.Sum256([]byte(ck.Value))
		w.mu.Lock()
		for k := range w.sessions {
			if k != own {
				delete(w.sessions, k)
			}
		}
		w.mu.Unlock()
	}
	done(rw, err)
}
