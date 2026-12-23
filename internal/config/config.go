// Package config reads and validates the galirl configuration file.
package config

import (
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Duration allows values like "3s" in TOML.
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	d.Duration = v
	return err
}

type Config struct {
	Server      Server      `toml:"server"`
	Auth        Auth        `toml:"auth"`
	Cameras     []Camera    `toml:"camera"`
	Switcher    Switcher    `toml:"switcher"`
	Output      Output      `toml:"output"`
	StreamerBot StreamerBot `toml:"streamerbot"`
	Alerts      Alerts      `toml:"alerts"`
	History     History     `toml:"history"`
}

type Server struct {
	HTTP       string   `toml:"http"`
	PublicHTTP bool     `toml:"public_http"`
	Domain     string   `toml:"domain"`
	HTTPS      string   `toml:"https"`
	PublicURL  string   `toml:"public_url"`
	MediaHost  string   `toml:"media_host"`
	SRTLA      string   `toml:"srtla"`
	SRT        string   `toml:"srt"`
	RTMP       string   `toml:"rtmp"`
	Latency    Duration `toml:"latency"`
	DataDir    string   `toml:"data_dir"`
}

type Auth struct {
	PasswordHash string `toml:"password_hash"`
	BridgeToken  string `toml:"bridge_token"`
	BotToken     string `toml:"bot_token"`
}

type Camera struct {
	Name       string `toml:"name"`
	PublishKey string `toml:"publish_key"`
	ReadKey    string `toml:"read_key"`
	Passphrase string `toml:"passphrase"`
}

type Switcher struct {
	Camera       string   `toml:"camera"`
	SceneLive    string   `toml:"scene_live"`
	SceneWeak    string   `toml:"scene_weak"`
	SceneOffline string   `toml:"scene_offline"`
	LiveKbps     float64  `toml:"live_kbps"`
	WeakKbps     float64  `toml:"weak_kbps"`
	LiveLoss     float64  `toml:"live_loss_percent"`
	WeakLoss     float64  `toml:"weak_loss_percent"`
	LiveAfter    Duration `toml:"live_after"`
	WeakAfter    Duration `toml:"weak_after"`
	OfflineAfter Duration `toml:"offline_after"`
}

type Output struct {
	Key     string   `toml:"key"`
	Targets []Target `toml:"target"`
}

type Target struct {
	Name    string `toml:"name"`
	URL     string `toml:"url"`
	Key     string `toml:"key"`
	Enabled bool   `toml:"enabled"`
}

type StreamerBot struct {
	Enabled  bool   `toml:"enabled"`
	Address  string `toml:"address"`
	Password string `toml:"password"`
}

type Alerts struct {
	DiscordWebhook string `toml:"discord_webhook"`
}

type History struct {
	KeepDays int `toml:"keep_days"`
}

// Default returns every default that is not a secret.
func Default() Config {
	return Config{
		Server: Server{
			HTTP: ":18088", HTTPS: ":443", SRTLA: ":15000", SRT: ":15001", RTMP: ":11935",
			Latency: Duration{2 * time.Second}, DataDir: "data",
		},
		Switcher: Switcher{
			SceneLive: "IRL Live", SceneWeak: "IRL Weak", SceneOffline: "IRL BRB",
			LiveKbps: 1500, WeakKbps: 800, LiveLoss: 2, WeakLoss: 10,
			LiveAfter: Duration{5 * time.Second}, WeakAfter: Duration{3 * time.Second},
			OfflineAfter: Duration{3 * time.Second},
		},
		StreamerBot: StreamerBot{Address: "ws://127.0.0.1:8080/"},
		History:     History{KeepDays: 90},
	}
}

// Read reads the file exactly as written, without validating it.
func Read(path string) (Config, error) {
	c := Default()
	md, err := toml.DecodeFile(path, &c)
	if err != nil {
		return c, err
	}
	if u := md.Undecoded(); len(u) > 0 {
		return c, fmt.Errorf("unknown setting %q (typo?)", u[0].String())
	}
	if c.Switcher.Camera == "" && len(c.Cameras) > 0 {
		c.Switcher.Camera = c.Cameras[0].Name
	}
	return c, nil
}

// Load reads and validates the file. A relative data_dir is resolved from the
// file's location.
func Load(path string) (Config, error) {
	c, err := Read(path)
	if err != nil {
		return c, err
	}
	if !filepath.IsAbs(c.Server.DataDir) {
		c.Server.DataDir = filepath.Join(filepath.Dir(path), c.Server.DataDir)
	}
	return c, c.Validate()
}

// Save validates c and replaces the file in one step, so a power failure never
// leaves half a file behind.
func Save(path string, c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	b, err := render(c)
	if err != nil {
		return err
	}
	if _, err := toml.Decode(string(b), new(Config)); err != nil {
		return errors.New("a setting contains characters that cannot be saved")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".galirl-*") // mode 0600
	if err != nil {
		return fmt.Errorf("cannot save the configuration: %w", err)
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

const minKey = 16

// Validate checks the configuration and reports all mistakes at once.
func (c Config) Validate() error {
	var errs []error
	bad := func(f string, a ...any) { errs = append(errs, fmt.Errorf(f, a...)) }

	for name, addr := range map[string]string{
		"server.http": c.Server.HTTP, "server.srtla": c.Server.SRTLA,
		"server.srt": c.Server.SRT, "server.rtmp": c.Server.RTMP, "server.https": c.Server.HTTPS,
	} {
		if addr == "" && (name == "server.srtla" || name == "server.rtmp") {
			continue // turned off
		}
		if _, _, err := net.SplitHostPort(addr); err != nil {
			bad("%s: %q is not an address like \":15000\"", name, addr)
		}
	}
	if d := c.Server.Latency.Duration; d < 100*time.Millisecond || d > 10*time.Second {
		bad("the buffer (latency) must be between 100ms and 10s")
	}
	if strings.ContainsAny(c.Server.Domain+c.Server.MediaHost, " /?#@") || strings.Contains(c.Server.Domain, ":") {
		bad("domain and media_host must be plain addresses like irl.example.com, without https:// or a path")
	}
	if u := c.Server.PublicURL; u != "" && !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		bad("the dashboard address (public_url) must start with https:// or http://")
	}
	if c.Auth.PasswordHash == "" {
		bad("auth.password_hash is missing (set it with \"galirl password\")")
	}

	// A key alone decides what it may do, so duplicates would be a hole.
	seen := map[string]string{}
	key := func(name, v string) {
		if len(v) < minKey {
			bad("%s needs at least %d characters", name, minKey)
			return
		}
		if strings.ContainsAny(v, " /?#&%:") {
			bad("%s must not contain spaces or URL special characters", name)
		}
		if other, dup := seen[v]; dup {
			bad("%s and %s must not be the same", name, other)
		}
		seen[v] = name
	}
	key("auth.bridge_token", c.Auth.BridgeToken)
	key("auth.bot_token", c.Auth.BotToken)
	key("output.key", c.Output.Key)

	if len(c.Cameras) == 0 {
		bad("at least one [[camera]] is required")
	}
	names := map[string]bool{}
	for i, cam := range c.Cameras {
		if cam.Name == "" || names[cam.Name] {
			bad("camera %d needs a unique name", i+1)
		}
		names[cam.Name] = true
		key("camera "+cam.Name+" publish_key", cam.PublishKey)
		key("camera "+cam.Name+" read_key", cam.ReadKey)
		if n := len(cam.Passphrase); n != 0 && (n < 10 || n > 79) {
			bad("camera %s: passphrase must have 10 to 79 characters", cam.Name)
		}
	}
	if len(c.Cameras) > 0 && !names[c.Switcher.Camera] {
		bad("switcher.camera %q does not exist", c.Switcher.Camera)
	}

	s := c.Switcher
	if s.SceneLive == "" || s.SceneWeak == "" || s.SceneOffline == "" {
		bad("all three scene names are required")
	}
	if s.WeakKbps <= 0 || s.LiveKbps < s.WeakKbps {
		bad("the bitrate for stable (live_kbps) must be at least the one for weak (weak_kbps), both above 0")
	}
	if s.LiveLoss <= 0 || s.WeakLoss < s.LiveLoss || s.WeakLoss > 100 {
		bad("the loss for weak (weak_loss_percent) must be at least the one for stable (live_loss_percent), both between 0 and 100")
	}
	if s.LiveAfter.Duration <= 0 || s.WeakAfter.Duration <= 0 || s.OfflineAfter.Duration <= 0 {
		bad("all delays for switching scenes must be above 0")
	}

	tn := map[string]bool{}
	for i, t := range c.Output.Targets {
		if t.Name == "" || tn[t.Name] {
			bad("multistream target %d needs a unique name", i+1)
		}
		tn[t.Name] = true
		u, err := url.Parse(t.URL)
		if err != nil || (u.Scheme != "rtmp" && u.Scheme != "rtmps") || u.Host == "" {
			bad("multistream target %s: the server URL must start with rtmp:// or rtmps://", t.Name)
		}
		if t.Enabled && t.Key == "" {
			bad("multistream target %s is enabled but has no stream key", t.Name)
		}
	}
	if w := c.Alerts.DiscordWebhook; w != "" && !strings.HasPrefix(w, "https://") {
		bad("the Discord webhook URL must start with https://")
	}
	if c.History.KeepDays < 1 {
		bad("keep_days must be at least 1")
	}
	return errors.Join(errs...)
}

// NewKey returns a random 160-bit key.
func NewKey() string {
	b := make([]byte, 20)
	_, _ = rand.Read(b) // never returns an error according to the Go docs
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
}

// NewCamera returns a camera with fresh keys.
func NewCamera(name string) Camera {
	return Camera{Name: name, PublishKey: NewKey(), ReadKey: NewKey()}
}

// WriteNew creates a new file and never overwrites an existing one.
func WriteNew(path, passwordHash string) error {
	c := Default()
	c.Auth = Auth{PasswordHash: passwordHash, BridgeToken: NewKey(), BotToken: NewKey()}
	c.Cameras = []Camera{NewCamera("Phone")}
	c.Switcher.Camera = "Phone"
	c.Output = Output{Key: NewKey(), Targets: []Target{
		{Name: "Twitch", URL: "rtmp://live.twitch.tv/app"},
		{Name: "YouTube", URL: "rtmps://a.rtmps.youtube.com/live2"},
		{Name: "Kick", URL: "rtmps://YOUR-KICK-ADDRESS/app"},
	}}
	b, err := render(c)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(b); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// SetPasswordHash replaces only the password line and keeps comments.
func SetPasswordHash(path, hash string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(b), "\n")
	found := false
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "password_hash") {
			lines[i] = "password_hash = '" + hash + "'"
			found = true
			break
		}
	}
	if !found {
		return errors.New("password_hash is not in the file")
	}
	// Write in place to keep owner and mode. Otherwise the service could no
	// longer read the file after a change made with sudo.
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600)
}
