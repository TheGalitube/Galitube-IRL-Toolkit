package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func fresh(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "galirl.toml")
	if err := WriteNew(p, "$2a$10$hash"); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNewFileIsValidAndPrivate(t *testing.T) {
	p := fresh(t)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Auth.PasswordHash != "$2a$10$hash" || c.Switcher.Camera != "Phone" || len(c.Output.Targets) != 3 {
		t.Fatalf("unexpected: %+v", c)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	if WriteNew(p, "x") == nil {
		t.Fatal("existing file was overwritten")
	}
}

func TestSetPasswordKeepsRest(t *testing.T) {
	p := fresh(t)
	before, _ := Load(p)
	os.Chmod(p, 0o640)
	if err := SetPasswordHash(p, "new"); err != nil {
		t.Fatal(err)
	}
	after, err := Load(p)
	if err != nil || after.Auth.PasswordHash != "new" || after.Cameras[0] != before.Cameras[0] {
		t.Fatalf("%v %+v", err, after)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o640 {
		t.Fatal("mode changed, the service could no longer read the file")
	}
}

func TestRejectsMistakes(t *testing.T) {
	for name, edit := range map[string]func(string) string{
		"typo":                func(s string) string { return strings.Replace(s, "weak_kbps", "weak_kbs", 1) },
		"swapped limits":      func(s string) string { return strings.Replace(s, "live_kbps = 1500", "live_kbps = 100", 1) },
		"enabled without key": func(s string) string { return strings.Replace(s, "enabled = false", "enabled = true", 1) },
		"short passphrase":    func(s string) string { return strings.Replace(s, `passphrase = ""`, `passphrase = "short"`, 1) },
	} {
		p := fresh(t)
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(edit(string(b))), 0o600)
		if _, err := Load(p); err == nil {
			t.Errorf("%s was not detected", name)
		}
	}
	c, _ := Load(fresh(t))
	c.Cameras[0].ReadKey = c.Cameras[0].PublishKey
	if c.Validate() == nil {
		t.Error("identical publish and read key was not detected")
	}
}

func TestSaveKeepsEverything(t *testing.T) {
	p := fresh(t)
	c, err := Read(p)
	if err != nil {
		t.Fatal(err)
	}
	c.Server.MediaHost, c.Server.Latency.Duration = "irl.example.com", 2500*time.Millisecond
	c.Server.PublicHTTP = true
	c.Cameras[0].Name, c.Switcher.Camera = `Cam "ä" \ <1>`, `Cam "ä" \ <1>`
	c.Cameras = append(c.Cameras, NewCamera("Second"))
	c.Output.Targets = append(c.Output.Targets[1:], Target{"Own", "rtmp://x/y", "a'b\"c?d=e", true})
	c.Switcher.LiveLoss, c.StreamerBot.Enabled, c.Alerts.DiscordWebhook = 1.5, true, "https://x/y"
	if err := Save(p, c); err != nil {
		t.Fatal(err)
	}
	got, err := Read(p)
	if err != nil || !reflect.DeepEqual(got, c) {
		t.Fatalf("%v\n%+v\n%+v", err, got, c)
	}
	if b, _ := os.ReadFile(p); !strings.Contains(string(b), "# Buffer against dropouts") {
		t.Fatal("explanations are gone")
	}
	bad := c
	bad.History.KeepDays = 0
	if Save(p, bad) == nil {
		t.Fatal("invalid configuration saved")
	}
	if es, _ := os.ReadDir(filepath.Dir(p)); len(es) != 1 {
		t.Fatal("temporary file left behind")
	}
}
