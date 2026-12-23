package web

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/app"
	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/config"
)

const pw = "a good password"

func setup(t *testing.T) (*app.App, *httptest.Server) {
	t.Helper()
	a, srv := idle(t)
	go a.Run(t.Context())
	return a, srv
}

// idle is an app that does not run, so tests may replace its configuration.
func idle(t *testing.T) (*app.App, *httptest.Server) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "galirl.toml")
	h, _ := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.MinCost)
	config.WriteNew(p, string(h))
	c, err := config.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	c.Server.SRT, c.Server.SRTLA, c.Server.RTMP = "127.0.0.1:0", "127.0.0.1:0", "127.0.0.1:0"
	c.Output.Targets[0].Key = "live_SECRET"
	a, err := app.New(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Listen(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(a, NewAuth(), func(f func(*config.Config) error) error {
		c, err := config.Read(p)
		if err == nil {
			err = f(&c)
		}
		if err == nil {
			err = config.Save(p, c)
		}
		if err == nil {
			a.Conf, err = config.Load(p)
		}
		return err
	}).Handler())
	t.Cleanup(srv.Close)
	return a, srv
}

func call(t *testing.T, c *http.Client, method, url, body string, hdr ...string) (int, string) {
	t.Helper()
	r, _ := http.NewRequest(method, url, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func client() *http.Client {
	j, _ := cookiejar.New(nil)
	return &http.Client{Jar: j, Timeout: 5 * time.Second}
}

func TestEverythingNeedsLogin(t *testing.T) {
	_, srv := setup(t)
	c := client()
	for _, e := range []string{
		"GET /api/events", "GET /api/setup", "GET /api/settings", "POST /api/settings", "POST /api/password", "GET /api/streams", "GET /api/streams/x", "GET /api/bot/status",
		"GET /api/bot/stop", "POST /api/scene", "POST /api/stream", "POST /api/auto", "POST /api/target", "POST /api/logout",
	} {
		m, p, _ := strings.Cut(e, " ")
		if code, _ := call(t, c, m, srv.URL+p, map[string]string{"POST": "{}"}[m]); code != 401 {
			t.Errorf("%s: %d", e, code)
		}
	}
	if code, _ := call(t, c, "GET", srv.URL+"/", ""); code != 200 {
		t.Error("home page", code)
	}
}

func TestLoginAndControls(t *testing.T) {
	a, srv := setup(t)
	c := client()
	if code, _ := call(t, c, "POST", srv.URL+"/api/login", `{"password":"`+pw+`"}`); code != 200 {
		t.Fatal(code)
	}
	if code, _ := call(t, c, "POST", srv.URL+"/api/auto", `{"on":false}`, "Content-Type", "text/plain"); code != 415 {
		t.Fatal("cross-site form accepted", code)
	}
	if code, _ := call(t, c, "POST", srv.URL+"/api/auto", `{"on":false}`); code != 200 || a.Status().Auto {
		t.Fatal("auto", code)
	}
	if code, b := call(t, c, "POST", srv.URL+"/api/scene", `{"scene":"X"}`); code != 409 || !strings.Contains(b, "OBS is not connected") {
		t.Fatal(code, b)
	}
	if code, _ := call(t, c, "POST", srv.URL+"/api/target", `{"name":"Twitch","on":true}`); code != 200 {
		t.Fatal(code)
	}
	if code, _ := call(t, c, "POST", srv.URL+"/api/target", `{"name":"YouTube","on":true}`); code != 409 {
		t.Fatal("target without key", code)
	}

	_, s := call(t, c, "GET", srv.URL+"/api/setup", "")
	for _, want := range []string{"srtla://", a.Conf.Cameras[0].ReadKey, "/bridge#" + a.Conf.Auth.BridgeToken, "latency=2000000"} {
		if !strings.Contains(strings.ReplaceAll(s, `\u0026`, "&"), want) {
			t.Errorf("setup without %q", want)
		}
	}
	res, err := c.Get(srv.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(res.Body).ReadString('\n')
	res.Body.Close()
	var st app.Status
	if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &st); err != nil || !st.Targets[0].Enabled || len(st.Cameras) != 1 {
		t.Fatal(err, line)
	}
	if strings.Contains(s+line, "SECRET") {
		t.Fatal("stream key leaked")
	}

	// Switches survive a restart.
	b, err := app.New(a.Conf)
	if err != nil || !b.Out.Status()[0].Enabled {
		t.Fatal("target off after restart", err)
	}

	bearer := "Bearer " + a.Conf.Auth.BotToken
	if _, r := call(t, client(), "GET", srv.URL+"/api/bot/auto?on=on", "", "Authorization", bearer); !strings.Contains(r, "switching is on") {
		t.Fatal(r)
	}
	if _, r := call(t, client(), "GET", srv.URL+"/api/bot/stop", "", "Authorization", bearer); !strings.Contains(r, `"ok":false`) {
		t.Fatal(r)
	}
	if code, _ := call(t, client(), "GET", srv.URL+"/api/setup", "", "Authorization", bearer); code != 401 {
		t.Fatal("bot may read setup", code)
	}
	call(t, c, "POST", srv.URL+"/api/logout", "{}")
	if code, _ := call(t, c, "GET", srv.URL+"/api/streams", ""); code != 401 {
		t.Fatal("after logout", code)
	}
}

func TestLoginLock(t *testing.T) {
	_, srv := setup(t)
	try := func(p, ip string) int {
		code, _ := call(t, client(), "POST", srv.URL+"/api/login", `{"password":"`+p+`"}`, "X-Forwarded-For", ip)
		return code
	}
	for range maxFails {
		if c := try("wrong", "1.1.1.1"); c != 403 {
			t.Fatal(c)
		}
	}
	if c := try(pw, "1.1.1.1"); c != 429 {
		t.Fatal("not locked", c)
	}
	if c := try(pw, "9.9.9.9, 1.1.1.1"); c != 429 {
		t.Fatal("lock bypassed with a forged header", c)
	}
	if c := try(pw, "2.2.2.2"); c != 200 {
		t.Fatal("other address locked as well", c)
	}
}

func TestPlainHTTPStaysLocal(t *testing.T) {
	h0 := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	h := private(false, h0)
	for from, want := range map[string]int{
		"127.0.0.1:1": 200, "192.168.1.5:1": 200, "[::ffff:10.0.0.2]:1": 200, "100.100.1.2:1": 200,
		"[fe80::1%en0]:1": 200, "[fd7a:115c:a1e0::1]:1": 200,
		"8.8.8.8:1": 403, "100.1.2.3:1": 403, "[2001:4860::1]:1": 403, "": 403,
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = from
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s: %d, want %d", from, w.Code, want)
		}
		r.TLS = &tls.ConnectionState{}
		w = httptest.NewRecorder()
		if h.ServeHTTP(w, r); w.Code != 200 {
			t.Errorf("%s with TLS: %d", from, w.Code)
		}
		r.TLS = nil
		w = httptest.NewRecorder()
		if private(true, h0).ServeHTTP(w, r); w.Code != 200 {
			t.Errorf("%s with public_http: %d", from, w.Code)
		}
	}
}

func TestSettings(t *testing.T) {
	a, srv := idle(t)
	c := client()
	call(t, c, "POST", srv.URL+"/api/login", `{"password":"`+pw+`"}`)
	before := a.Conf
	get := func() (s Settings, raw string) {
		code, b := call(t, c, "GET", srv.URL+"/api/settings", "")
		if err := json.Unmarshal([]byte(b), &s); code != 200 || err != nil {
			t.Fatal(code, err)
		}
		return s, b
	}
	save := func(s Settings) (int, string) {
		b, _ := json.Marshal(s)
		return call(t, c, "POST", srv.URL+"/api/settings", string(b))
	}
	secret := func(s string) *string { return &s }

	s, _ := get()
	s.Targets[0].Key = secret(" live_SECRET ")
	s.Targets = s.Targets[:2]
	s.Discord = secret("https://discord.test/SECRET")
	s.StreamerBot.Password = secret("SECRET")
	s.Cameras[0].Name, s.Switcher.Camera = "Main phone", "Main phone"
	s.Cameras = append(s.Cameras, CameraSettings{Name: "GoPro"})
	s.MediaHost, s.PublicHTTP = "irl.example.com", true
	if code, b := save(s); code != 200 {
		t.Fatal(code, b)
	}
	n := a.Conf
	if n.Output.Targets[0].Key != "live_SECRET" || len(n.Output.Targets) != 2 || n.Server.MediaHost != "irl.example.com" || !n.Server.PublicHTTP || before.Server.PublicHTTP ||
		n.Cameras[0].PublishKey != before.Cameras[0].PublishKey || len(n.Cameras) != 2 || n.Cameras[1].ReadKey == "" {
		t.Fatalf("%+v", n)
	}

	s, raw := get()
	if strings.Contains(raw, "SECRET") || !s.Targets[0].KeySet || !s.DiscordSet || !s.StreamerBot.PasswordSet {
		t.Fatal(raw)
	}
	s.Cameras[0].NewKeys = true
	s.Discord = secret("")
	if code, b := save(s); code != 200 {
		t.Fatal(code, b)
	}
	if a.Conf.Output.Targets[0].Key != "live_SECRET" || a.Conf.Alerts.DiscordWebhook != "" || a.Conf.Cameras[0].PublishKey == n.Cameras[0].PublishKey {
		t.Fatalf("%+v", a.Conf)
	}
	s.Switcher.LiveKbps = 1
	if code, b := save(s); code != 409 || !strings.Contains(b, "live_kbps") {
		t.Fatal(code, b)
	}

	other := client()
	call(t, other, "POST", srv.URL+"/api/login", `{"password":"`+pw+`"}`)
	if code, _ := call(t, c, "POST", srv.URL+"/api/password", `{"old":"wrong","new":"another password"}`); code != 403 {
		t.Fatal(code)
	}
	if code, b := call(t, c, "POST", srv.URL+"/api/password", `{"old":"`+pw+`","new":"another password"}`); code != 200 {
		t.Fatal(code, b)
	}
	if code, _ := call(t, other, "GET", srv.URL+"/api/streams", ""); code != 401 {
		t.Fatal("other devices stay logged in", code)
	}
	if code, _ := call(t, c, "GET", srv.URL+"/api/streams", ""); code != 200 {
		t.Fatal("own session lost", code)
	}
	if code, _ := call(t, client(), "POST", srv.URL+"/api/login", `{"password":"another password"}`); code != 200 {
		t.Fatal(code)
	}
}
