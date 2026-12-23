package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/config"
)

func free(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// Saving in the dashboard restarts everything on the same ports, and the
// browser stays logged in.
func TestSaveRestarts(t *testing.T) {
	p := filepath.Join(t.TempDir(), "galirl.toml")
	h, _ := bcrypt.GenerateFromPassword([]byte("a good password"), bcrypt.MinCost)
	if err := config.WriteNew(p, string(h)); err != nil {
		t.Fatal(err)
	}
	c, _ := config.Read(p)
	c.Server.HTTP, c.Server.SRTLA, c.Server.SRT, c.Server.RTMP = free(t), free(t), free(t), free(t)
	if err := config.Save(p, c); err != nil {
		t.Fatal(err)
	}
	s := New(p)
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- s.Run(ctx, s) }()

	jar, _ := cookiejar.New(nil)
	hc := &http.Client{Jar: jar, Timeout: 5 * time.Second}
	base := "http://" + c.Server.HTTP
	do := func(path, body string) (int, string) {
		m := http.MethodGet
		if body != "" {
			m = http.MethodPost
		}
		r, _ := http.NewRequest(m, base+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		res, err := hc.Do(r)
		if err != nil {
			return 0, err.Error()
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for range 100 {
			if ok() {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("timed out: " + what)
	}
	until("start", func() bool { code, _ := do("/api/login", `{"password":"a good password"}`); return code == 200 })

	events, err := hc.Get(base + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer events.Body.Close()
	for i, name := range []string{"one.example.com", "two.example.com"} {
		_, set := do("/api/settings", "")
		old := c.Server.MediaHost
		set = strings.Replace(set, `"media_host":"`+old+`"`, `"media_host":"`+name+`"`, 1)
		if code, b := do("/api/settings", set); code != 200 {
			t.Fatal(i, code, b)
		}
		c.Server.MediaHost = name
		until("restart", func() bool { code, b := do("/api/settings", ""); return code == 200 && strings.Contains(b, name) })
	}
	// Access from the internet without HTTPS can be allowed and taken back.
	public := func() int {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = "8.8.8.8:1234"
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w.Code
	}
	if code := public(); code != 403 {
		t.Fatal("open to the internet by default", code)
	}
	for _, x := range []struct {
		from, to string
		want     int
	}{{"false", "true", 200}, {"true", "false", 403}} {
		_, set := do("/api/settings", "")
		changed := strings.Replace(set, `"public_http":`+x.from, `"public_http":`+x.to, 1)
		if code, b := do("/api/settings", changed); code != 200 || changed == set {
			t.Fatal(code, b)
		}
		until("public_http "+x.to, func() bool { return public() == x.want })
	}

	// The old event stream ended, so the browser reconnects.
	if _, err := io.Copy(io.Discard, events.Body); err != nil {
		t.Fatal(err)
	}
	if l, err := net.Listen("tcp", c.Server.RTMP); err == nil {
		l.Close()
		t.Fatal("RTMP is not listening after the restart")
	}
	cancel()
	select {
	case err := <-ended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("does not stop")
	}
}
