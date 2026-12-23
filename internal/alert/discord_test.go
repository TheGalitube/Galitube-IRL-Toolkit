package alert

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestRetriesAfterRateLimit(t *testing.T) {
	var calls atomic.Int32
	got := make(chan map[string]any, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "0.1")
			w.WriteHeader(429)
			return
		}
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		got <- m
		w.WriteHeader(204)
	}))
	defer srv.Close()
	d := NewDiscord(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go d.Run(ctx)
	d.Send("hello @everyone")
	select {
	case m := <-got:
		if m["content"] != "hello @everyone" || m["allowed_mentions"] == nil {
			t.Fatal(m)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("no message")
	}
	NewDiscord("").Send("ignored")
}
