package bridge

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const token = "bridge-token-123456"

func dial(t *testing.T, url, tok string, level int) *websocket.Conn {
	t.Helper()
	ws, _, err := websocket.DefaultDialer.Dial(strings.Replace(url, "http", "ws", 1), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close() })
	ws.WriteJSON(message{Type: "hello", Token: tok, OBS: &OBS{Scene: "A", Scenes: []string{"A", "B"}, Level: level, StreamerBot: true}})
	return ws
}

func next(t *testing.T, ws *websocket.Conn) message {
	t.Helper()
	ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		var m message
		if err := ws.ReadJSON(&m); err != nil {
			t.Fatal(err)
		}
		if m.Type != "ping" {
			return m
		}
	}
}

func TestBridge(t *testing.T) {
	b := New(token, Settings{Fallback: "BRB"})
	srv := httptest.NewServer(b)
	defer srv.Close()
	ctx := context.Background()

	if err := b.SetScene(ctx, "B"); !errors.Is(err, ErrOffline) {
		t.Fatal(err)
	}
	if m := next(t, dial(t, srv.URL, "wrong", 5)); m.Type != "refused" || m.Error != "token" {
		t.Fatalf("%+v", m)
	}

	ws := dial(t, srv.URL, token, 4)
	if m := next(t, ws); m.Type != "settings" || m.Settings.Fallback != "BRB" {
		t.Fatalf("%+v", m)
	}
	if m := next(t, dial(t, srv.URL, token, 5)); m.Error != "busy" {
		t.Fatalf("second source: %+v", m)
	}
	if err := b.StartStream(ctx); !errors.Is(err, ErrRights) {
		t.Fatal("permissions not checked:", err)
	}
	if err := b.SetScene(ctx, "does not exist"); err == nil {
		t.Fatal("unknown scene accepted")
	}

	go func() {
		m := next(t, ws)
		ws.WriteJSON(message{Type: "state", OBS: &OBS{Scene: m.Arg, Scenes: []string{"A", "B"}, Level: 5, StreamerBot: true}})
		ws.WriteJSON(message{Type: "result", ID: m.ID, OK: true})
		m = next(t, ws)
		ws.WriteJSON(message{Type: "result", ID: m.ID, Error: "broken"})
	}()
	if err := b.SetScene(ctx, "B"); err != nil || b.State().Scene != "B" {
		t.Fatal(err, b.State())
	}
	if err := b.StopStream(ctx); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatal(err)
	}
	b.Event("IRL Offline", map[string]any{"bitrate": 0})
	if m := next(t, ws); m.Type != "event" || m.Cmd != "IRL Offline" {
		t.Fatalf("%+v", m)
	}

	// A disconnect aborts waiting commands at once.
	go func() { next(t, ws); ws.Close() }()
	if err := b.SetScene(ctx, "A"); !errors.Is(err, ErrOffline) {
		t.Fatal(err)
	}
}
