// Package bridge talks to the browser source in OBS. The source opens the
// connection itself, so the OBS PC needs no open port.
package bridge

import (
	"context"
	"crypto/subtle"
	"errors"
	"log"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

var (
	ErrOffline = errors.New("OBS is not connected")
	ErrTimeout = errors.New("OBS did not answer")
	ErrRights  = errors.New("the bridge source needs full access permission in OBS")
)

// OBS permission levels from obs-browser: 4 may switch scenes, 5 may do anything.
const (
	levelScene = 4
	levelAll   = 5
)

type OBS struct {
	Connected   bool     `json:"connected"`
	Scene       string   `json:"scene"`
	Scenes      []string `json:"scenes"`
	Streaming   bool     `json:"streaming"`
	Level       int      `json:"level"`
	StreamerBot bool     `json:"streamerbot"`
}

// Settings is sent to the source after it has authenticated.
type Settings struct {
	Fallback    string       `json:"fallback"`
	Managed     []string     `json:"managed"`
	Auto        bool         `json:"auto"`
	StreamerBot *StreamerBot `json:"streamerbot,omitempty"`
}

type StreamerBot struct {
	Address  string `json:"address"`
	Password string `json:"password"`
}

type message struct {
	Type string `json:"type"`
	// source → server
	Token string `json:"token,omitempty"`
	OBS   *OBS   `json:"obs,omitempty"`
	OK    bool   `json:"ok,omitempty"`
	Error string `json:"error,omitempty"`
	// server → source
	Settings *Settings      `json:"settings,omitempty"`
	Cmd      string         `json:"cmd,omitempty"`
	Arg      string         `json:"arg,omitempty"`
	Args     map[string]any `json:"args,omitempty"`
	// both
	ID uint64 `json:"id,omitempty"`
}

type session struct {
	out     chan message
	done    chan struct{}
	once    sync.Once
	waiting map[uint64]chan message
}

func (s *session) close() { s.once.Do(func() { close(s.done) }) }

type Bridge struct {
	token    string
	settings Settings
	// OnChange is called after every change of the OBS state.
	OnChange func()

	mu   sync.Mutex
	cur  *session
	obs  OBS
	next uint64
}

func New(token string, s Settings) *Bridge {
	return &Bridge{token: token, settings: s, OnChange: func() {}}
}

// SetAuto tells the source whether it may switch to the BRB scene by itself
// when the server is gone.
func (b *Bridge) SetAuto(on bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.settings.Auto = on
	if b.cur != nil {
		set := b.settings
		select {
		case b.cur.out <- message{Type: "settings", Settings: &set}:
		default:
		}
	}
}

// Close disconnects the source. It reconnects by itself after a restart.
func (b *Bridge) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cur != nil {
		b.cur.close()
	}
}

func (b *Bridge) State() OBS {
	b.mu.Lock()
	defer b.mu.Unlock()
	o := b.obs
	o.Scenes = slices.Clone(o.Scenes)
	return o
}

// Authentication uses the token in the first message, not cookies. Other
// websites do not have it, so every origin is allowed.
var upgrader = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}

const (
	helloTimeout = 5 * time.Second
	pingEvery    = 3 * time.Second
	deadAfter    = 10 * time.Second
	cmdTimeout   = 5 * time.Second
)

func (b *Bridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	ws.SetReadLimit(64 << 10)
	_ = ws.SetReadDeadline(time.Now().Add(helloTimeout))
	refuse := func(why string) {
		_ = ws.SetWriteDeadline(time.Now().Add(time.Second))
		_ = ws.WriteJSON(message{Type: "refused", Error: why})
	}
	var hello message
	if ws.ReadJSON(&hello) != nil || hello.Type != "hello" || hello.OBS == nil {
		return
	}
	if subtle.ConstantTimeCompare([]byte(hello.Token), []byte(b.token)) != 1 {
		time.Sleep(time.Second)
		refuse("token")
		return
	}

	s := &session{out: make(chan message, 32), done: make(chan struct{}), waiting: map[uint64]chan message{}}
	b.mu.Lock()
	if b.cur != nil {
		// Two sources would keep switching each other's scenes.
		b.mu.Unlock()
		refuse("busy")
		return
	}
	b.cur = s
	b.setOBS(*hello.OBS)
	set := b.settings
	s.out <- message{Type: "settings", Settings: &set}
	b.mu.Unlock()
	log.Printf("obs: bridge connected")
	b.OnChange()

	defer func() {
		s.close()
		b.mu.Lock()
		b.cur, b.obs = nil, OBS{}
		b.mu.Unlock()
		log.Printf("obs: bridge disconnected")
		b.OnChange()
	}()

	go b.write(ws, s)
	alive := func(string) error { return ws.SetReadDeadline(time.Now().Add(deadAfter)) }
	ws.SetPongHandler(alive)
	_ = alive("")
	for {
		var m message
		if ws.ReadJSON(&m) != nil {
			return
		}
		_ = alive("")
		switch {
		case m.Type == "state" && m.OBS != nil:
			b.mu.Lock()
			b.setOBS(*m.OBS)
			b.mu.Unlock()
			b.OnChange()
		case m.Type == "result":
			b.mu.Lock()
			if ch := s.waiting[m.ID]; ch != nil {
				ch <- m // buffered, exactly one answer
				delete(s.waiting, m.ID)
			}
			b.mu.Unlock()
		}
	}
}

func (b *Bridge) setOBS(o OBS) {
	o.Connected = true
	if len(o.Scenes) > 200 {
		o.Scenes = o.Scenes[:200]
	}
	b.obs = o
}

func (b *Bridge) write(ws *websocket.Conn, s *session) {
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	defer ws.Close()
	for {
		_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		select {
		case <-s.done:
			return
		case <-t.C:
			// As JSON, because web pages cannot see WebSocket pings. This way
			// the source also notices when the server is gone.
			if ws.WriteJSON(message{Type: "ping"}) != nil || ws.WriteMessage(websocket.PingMessage, nil) != nil {
				return
			}
		case m := <-s.out:
			if ws.WriteJSON(m) != nil {
				return
			}
		}
	}
}

func (b *Bridge) do(ctx context.Context, level int, cmd, arg string) error {
	b.mu.Lock()
	s := b.cur
	if s == nil {
		b.mu.Unlock()
		return ErrOffline
	}
	if b.obs.Level < level {
		b.mu.Unlock()
		return ErrRights
	}
	b.next++
	id := b.next
	ch := make(chan message, 1)
	s.waiting[id] = ch
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(s.waiting, id)
		b.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(ctx, cmdTimeout)
	defer cancel()
	select {
	case s.out <- message{Type: "cmd", ID: id, Cmd: cmd, Arg: arg}:
	case <-s.done:
		return ErrOffline
	case <-ctx.Done():
		return ErrTimeout
	}
	select {
	case m := <-ch:
		if !m.OK {
			return errors.New("OBS: " + m.Error)
		}
		return nil
	case <-s.done:
		return ErrOffline
	case <-ctx.Done():
		return ErrTimeout
	}
}

func (b *Bridge) SetScene(ctx context.Context, name string) error {
	if o := b.State(); o.Connected && !slices.Contains(o.Scenes, name) {
		return errors.New("scene \"" + name + "\" does not exist in OBS")
	}
	return b.do(ctx, levelScene, "scene", name)
}

func (b *Bridge) StartStream(ctx context.Context) error { return b.do(ctx, levelAll, "start", "") }
func (b *Bridge) StopStream(ctx context.Context) error  { return b.do(ctx, levelAll, "stop", "") }

// Event triggers the action name in Streamer.bot. Without a connection it
// does nothing, since replaying stale events would only confuse.
func (b *Bridge) Event(name string, args map[string]any) {
	b.mu.Lock()
	s, ok := b.cur, b.obs.StreamerBot
	b.mu.Unlock()
	if s == nil || !ok {
		return
	}
	select {
	case s.out <- message{Type: "event", Cmd: name, Args: args}:
	default:
	}
}
