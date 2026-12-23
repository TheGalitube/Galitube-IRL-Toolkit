// Package web serves the dashboard, the bridge page and the API.
package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/app"
	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/config"
	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/history"
)

//go:embed static
var static embed.FS

const (
	cookie      = "galirl"
	loginFor    = 30 * 24 * time.Hour
	maxFails    = 5
	lockFor     = time.Minute
	maxSessions = 100
)

type Web struct {
	app *app.App
	*Auth
	// update changes the configuration file and restarts the app with it.
	update func(func(*config.Config) error) error
}

// Auth holds logins. It outlives a restart of the app.
type Auth struct {
	mu       sync.Mutex
	sessions map[[32]byte]time.Time
	fails    map[string]*failure
	hashing  chan struct{}
}

func NewAuth() *Auth {
	return &Auth{sessions: map[[32]byte]time.Time{}, fails: map[string]*failure{}, hashing: make(chan struct{}, 1)}
}

type failure struct {
	n     int
	until time.Time
}

func New(a *app.App, auth *Auth, update func(func(*config.Config) error) error) *Web {
	return &Web{a, auth, update}
}

func (w *Web) Handler() http.Handler {
	files, _ := fs.Sub(static, "static")
	page := func(name string) http.HandlerFunc {
		return func(rw http.ResponseWriter, r *http.Request) { http.ServeFileFS(rw, r, files, name) }
	}
	m := http.NewServeMux()
	m.HandleFunc("GET /{$}", page("index.html"))
	m.HandleFunc("GET /bridge", page("bridge.html"))
	m.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(files)))
	m.Handle("GET /api/bridge", w.app.Bridge)
	m.HandleFunc("POST /api/login", w.login)

	in := func(h http.HandlerFunc) http.HandlerFunc {
		return func(rw http.ResponseWriter, r *http.Request) {
			if !w.loggedIn(r) {
				fail(rw, http.StatusUnauthorized, errors.New("please log in"))
				return
			}
			h(rw, r)
		}
	}
	m.HandleFunc("POST /api/logout", in(w.logout))
	m.HandleFunc("GET /api/events", in(w.events))
	m.HandleFunc("GET /api/setup", in(w.setup))
	m.HandleFunc("GET /api/settings", in(w.settings))
	m.HandleFunc("POST /api/settings", in(w.saveSettings))
	m.HandleFunc("POST /api/password", in(w.password))
	m.HandleFunc("GET /api/streams", in(func(rw http.ResponseWriter, r *http.Request) { reply(rw, w.app.History.List(30)) }))
	m.HandleFunc("GET /api/streams/{id}", in(w.stream))
	m.HandleFunc("POST /api/scene", in(w.scene))
	m.HandleFunc("POST /api/stream", in(w.obsStream))
	m.HandleFunc("POST /api/auto", in(w.auto))
	m.HandleFunc("POST /api/target", in(w.target))

	bot := func(h func(*http.Request) (string, error)) http.HandlerFunc {
		return func(rw http.ResponseWriter, r *http.Request) {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if subtle.ConstantTimeCompare([]byte(got), []byte(w.app.Conf.Auth.BotToken)) != 1 {
				fail(rw, http.StatusUnauthorized, errors.New("bot_token is missing or wrong"))
				return
			}
			text, err := h(r)
			if err != nil {
				text = "That did not work: " + err.Error()
			}
			// Always 200, so Streamer.bot can post the text in chat.
			reply(rw, map[string]any{"ok": err == nil, "text": text})
		}
	}
	// GET, because "Fetch URL" in Streamer.bot can do nothing else. The key
	// in the header keeps a plain link from triggering anything.
	m.HandleFunc("GET /api/bot/status", bot(w.botStatus))
	m.HandleFunc("GET /api/bot/scene", bot(w.botScene))
	m.HandleFunc("GET /api/bot/auto", bot(w.botAuto))
	m.HandleFunc("GET /api/bot/start", bot(func(r *http.Request) (string, error) {
		return "Stream is starting.", w.app.Bridge.StartStream(r.Context())
	}))
	m.HandleFunc("GET /api/bot/stop", bot(func(r *http.Request) (string, error) {
		return "Stream is stopping.", w.app.Bridge.StopStream(r.Context())
	}))
	return private(w.app.Conf.Server.PublicHTTP, guard(m))
}

// private keeps passwords and keys from crossing the internet unencrypted:
// plain HTTP is only served to the local machine, home networks and Tailscale,
// unless the user allows everyone.
func private(everyone bool, next http.Handler) http.Handler {
	if everyone {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a, err := netip.ParseAddrPort(r.RemoteAddr); r.TLS == nil && (err != nil || !isLocal(a.Addr().Unmap())) {
			http.Error(w, "Without HTTPS, the dashboard only answers devices in the home network or Tailscale.\n"+
				"Use Tailscale, or set up a domain in the settings.\n"+
				"To allow it anyway, set public_http = true in galirl.toml and restart galirl.", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

var tailscale = netip.MustParsePrefix("100.64.0.0/10")

func isLocal(a netip.Addr) bool {
	if a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || tailscale.Contains(a) {
		return true
	}
	if !a.Is6() {
		return false
	}
	// Home networks often use public IPv6 addresses. Same subnet = same network.
	own, _ := net.InterfaceAddrs()
	for _, o := range own {
		if n, ok := o.(*net.IPNet); ok && n.IP.To4() == nil && n.Contains(a.AsSlice()) {
			if ones, _ := n.Mask.Size(); ones >= 64 {
				return true
			}
		}
	}
	return false
}

func guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-cache")
		csp := "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; manifest-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'self'"
		if r.URL.Path == "/bridge" {
			// The bridge also talks to Streamer.bot on the OBS PC.
			csp = strings.Replace(csp, "connect-src 'self'", "connect-src 'self' ws: wss:", 1)
		} else {
			csp += "; frame-ancestors 'none'"
		}
		h.Set("Content-Security-Policy", csp)
		if r.Method == http.MethodPost {
			// Blocks cross-site forms, together with SameSite cookies.
			if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				fail(w, http.StatusUnsupportedMediaType, errors.New("expected JSON"))
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		}
		next.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

func body[T any](w http.ResponseWriter, r *http.Request) (v T, ok bool) {
	if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
		fail(w, http.StatusBadRequest, errors.New("could not read the request"))
		return v, false
	}
	return v, true
}

func done(w http.ResponseWriter, err error) {
	if err != nil {
		fail(w, http.StatusConflict, err)
		return
	}
	reply(w, map[string]bool{"ok": true})
}

// clientIP trusts X-Forwarded-For only from a proxy on the same machine
// (such as "tailscale serve") and uses the entry that proxy appended.
func clientIP(r *http.Request) string {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if f := r.Header.Get("X-Forwarded-For"); f != "" {
			parts := strings.Split(f, ",")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	return host
}

// checkPassword limits attempts per address and answers the request on failure.
func (w *Web) checkPassword(rw http.ResponseWriter, r *http.Request, pw string) bool {
	ip, now := clientIP(r), time.Now()
	w.mu.Lock()
	for k, f := range w.fails {
		if now.After(f.until) {
			delete(w.fails, k)
		}
	}
	f := w.fails[ip]
	if (f != nil && f.n >= maxFails) || (f == nil && len(w.fails) >= 10000) {
		w.mu.Unlock()
		rw.Header().Set("Retry-After", "60")
		fail(rw, http.StatusTooManyRequests, errors.New("too many attempts, please wait a minute"))
		return false
	}
	// Count before checking, or parallel requests would get around the lock.
	if f == nil {
		f = &failure{}
		w.fails[ip] = f
	}
	f.n++
	f.until = now.Add(lockFor)
	w.mu.Unlock()

	w.hashing <- struct{}{} // bcrypt is slow on purpose, only one at a time on a Pi
	err := bcrypt.CompareHashAndPassword([]byte(w.app.Conf.Auth.PasswordHash), []byte(pw))
	<-w.hashing
	if err != nil {
		fail(rw, http.StatusForbidden, errors.New("wrong password"))
		return false
	}
	w.mu.Lock()
	delete(w.fails, ip)
	w.mu.Unlock()
	return true
}

func (w *Web) login(rw http.ResponseWriter, r *http.Request) {
	in, ok := body[struct{ Password string }](rw, r)
	if !ok {
		return
	}
	if !w.checkPassword(rw, r, in.Password) {
		return
	}
	now := time.Now()
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	tok := hex.EncodeToString(b)
	w.mu.Lock()
	for k, exp := range w.sessions {
		if now.After(exp) || len(w.sessions) >= maxSessions {
			delete(w.sessions, k)
		}
	}
	w.sessions[sha256.Sum256([]byte(tok))] = now.Add(loginFor)
	w.mu.Unlock()
	http.SetCookie(rw, &http.Cookie{
		Name: cookie, Value: tok, Path: "/", MaxAge: int(loginFor.Seconds()), HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
	})
	reply(rw, map[string]bool{"ok": true})
}

func (w *Web) loggedIn(r *http.Request) bool {
	c, err := r.Cookie(cookie)
	if err != nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return time.Now().Before(w.sessions[sha256.Sum256([]byte(c.Value))])
}

func (w *Web) logout(rw http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookie); err == nil {
		w.mu.Lock()
		delete(w.sessions, sha256.Sum256([]byte(c.Value)))
		w.mu.Unlock()
	}
	http.SetCookie(rw, &http.Cookie{Name: cookie, Path: "/", MaxAge: -1})
	reply(rw, map[string]bool{"ok": true})
}

// events sends the status every second as server-sent events.
func (w *Web) events(rw http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(rw)
	rw.Header().Set("Content-Type", "text/event-stream")
	ch, stop := w.app.Watch()
	defer stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-w.app.Done():
			return
		case st := <-ch:
			if !w.loggedIn(r) {
				return
			}
			b, _ := json.Marshal(st)
			_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := fmt.Fprintf(rw, "data: %s\n\n", b); err != nil || rc.Flush() != nil {
				return
			}
		}
	}
}

func (w *Web) scene(rw http.ResponseWriter, r *http.Request) {
	if in, ok := body[struct{ Scene string }](rw, r); ok {
		done(rw, w.app.Bridge.SetScene(r.Context(), in.Scene))
	}
}

func (w *Web) obsStream(rw http.ResponseWriter, r *http.Request) {
	if in, ok := body[struct{ On bool }](rw, r); ok {
		do := w.app.Bridge.StopStream
		if in.On {
			do = w.app.Bridge.StartStream
		}
		done(rw, do(r.Context()))
	}
}

func (w *Web) auto(rw http.ResponseWriter, r *http.Request) {
	if in, ok := body[struct{ On bool }](rw, r); ok {
		w.app.SetAuto(in.On)
		done(rw, nil)
	}
}

func (w *Web) target(rw http.ResponseWriter, r *http.Request) {
	if in, ok := body[struct {
		Name string
		On   bool
	}](rw, r); ok {
		done(rw, w.app.SetTarget(in.Name, in.On))
	}
}

func (w *Web) stream(rw http.ResponseWriter, r *http.Request) {
	sum, pts, err := w.app.History.Read(r.PathValue("id"))
	if errors.Is(err, history.ErrNotFound) {
		fail(rw, http.StatusNotFound, err)
		return
	}
	reply(rw, map[string]any{"summary": sum, "points": pts})
}

type address struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type guide struct {
	Title string    `json:"title"`
	Items []address `json:"items"`
}

// setup returns ready-made addresses to copy. It never includes platform keys.
func (w *Web) setup(rw http.ResponseWriter, r *http.Request) {
	c := w.app.Conf
	host := c.Server.MediaHost
	if host == "" {
		host = r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
	}
	base := strings.TrimSuffix(c.Server.PublicURL, "/")
	if base == "" && c.Server.Domain != "" {
		base = "https://" + c.Server.Domain
	}
	if base == "" {
		scheme := "http"
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			scheme = "https"
		}
		base = scheme + "://" + r.Host
	}
	at := func(listen string) string {
		_, port, _ := net.SplitHostPort(listen)
		return net.JoinHostPort(strings.Trim(host, "[]"), port)
	}
	var out []guide
	for _, cam := range c.Cameras {
		g := guide{Title: "Camera: " + cam.Name}
		add := func(l, v string) { g.Items = append(g.Items, address{l, v}) }
		q := "?streamid=" + url.QueryEscape(cam.PublishKey)
		if c.Server.SRTLA != "" {
			add("Moblin / IRL Pro, bonded (SRTLA)", "srtla://"+at(c.Server.SRTLA)+q)
		}
		add("Single connection, also over Tailscale (SRT)", "srt://"+at(c.Server.SRT)+q)
		if c.Server.RTMP != "" {
			add("GoPro, DJI, Larix (RTMP)", "rtmp://"+at(c.Server.RTMP)+"/live/"+cam.PublishKey)
		}
		// ffmpeg inside OBS expects latency in microseconds.
		read := "srt://" + at(c.Server.SRT) + "?mode=caller&latency=" +
			strconv.FormatInt(c.Server.Latency.Microseconds(), 10) + "&streamid=" + url.QueryEscape(cam.ReadKey)
		if cam.Passphrase != "" {
			add("Passphrase for phone and OBS", cam.Passphrase)
			read += "&passphrase=" + url.QueryEscape(cam.Passphrase)
		}
		add("OBS media source, input", read)
		add("OBS media source, input format", "mpegts")
		out = append(out, g)
	}
	out = append(out, guide{"OBS control", []address{
		{"Browser source URL (page permissions: full access)", base + "/bridge#" + c.Auth.BridgeToken},
	}})
	if c.Server.RTMP != "" {
		out = append(out, guide{"Multistream from OBS", []address{
			{"Server", "rtmp://" + at(c.Server.RTMP) + "/out"}, {"Stream key", c.Output.Key},
		}})
	}
	out = append(out, guide{"Streamer.bot, Fetch URL", []address{
		{"URL for !bitrate", base + "/api/bot/status"},
		{"URL for !scene", base + "/api/bot/scene?name=%rawInputUrlEncoded%"},
		{"URL for !auto", base + "/api/bot/auto?on=%rawInputUrlEncoded%"},
		{"URL for !start", base + "/api/bot/start"},
		{"URL for !stop", base + "/api/bot/stop"},
		{"Header name", "Authorization"},
		{"Header value", "Bearer " + c.Auth.BotToken},
	}})
	rw.Header().Set("Cache-Control", "no-store")
	reply(rw, out)
}

func (w *Web) botStatus(*http.Request) (string, error) {
	s := w.app.Status()
	for _, c := range s.Cameras {
		if !c.Main {
			continue
		}
		if !c.Connected {
			return "No video right now.", nil
		}

		t := fmt.Sprintf("%.1f Mbit/s, %.0f%% loss", c.Kbps/1000, c.Loss)
		if c.RTT > 0 {
			t += fmt.Sprintf(", %.0f ms ping", c.RTT)
		}
		if n := len(c.Links); n > 1 {
			t += fmt.Sprintf(", %d links", n)
		}
		return t + ".", nil
	}
	return "No measurements yet.", nil
}

func (w *Web) botScene(r *http.Request) (string, error) {
	name, err := w.app.FindScene(r.URL.Query().Get("name"))
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	return "Scene: " + name, w.app.Bridge.SetScene(ctx, name)
}

func (w *Web) botAuto(r *http.Request) (string, error) {
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("on"))) {
	case "on", "1":
		w.app.SetAuto(true)
		return "Auto switching is on.", nil
	case "off", "0":
		w.app.SetAuto(false)
		return "Auto switching is off.", nil
	}
	return "", errors.New("please add \"on\" or \"off\"")
}
