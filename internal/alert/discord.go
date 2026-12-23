// Package alert sends messages to Discord.
package alert

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"time"
)

type Discord struct {
	url    string
	queue  chan string
	client http.Client
}

// NewDiscord returns a usable value even without a URL.
func NewDiscord(url string) *Discord {
	return &Discord{url: url, queue: make(chan string, 16), client: http.Client{Timeout: 10 * time.Second}}
}

// Send never blocks. Messages are dropped while Discord is unreachable.
func (d *Discord) Send(text string) {
	if d.url == "" {
		return
	}
	select {
	case d.queue <- text:
	default:
	}
}

func (d *Discord) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case t := <-d.queue:
			wait, err := d.post(ctx, t)
			if wait > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
				}
				_, err = d.post(ctx, t)
			}
			if err != nil && ctx.Err() == nil {
				log.Printf("discord: %v", err)
			}
		}
	}
}

func (d *Discord) post(ctx context.Context, text string) (retry time.Duration, err error) {
	body, _ := json.Marshal(map[string]any{
		"content": text, "allowed_mentions": map[string]any{"parse": []string{}},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.url, bytes.NewReader(body))
	if err != nil {
		return 0, errNoURL
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := d.client.Do(req)
	if err != nil {
		// The net/http error text contains the secret URL.
		return 5 * time.Second, errNoURL
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	if res.StatusCode < 300 {
		return 0, nil
	}
	err = fmt.Errorf("response %s", res.Status)
	if res.StatusCode == http.StatusTooManyRequests {
		sec, _ := strconv.ParseFloat(res.Header.Get("Retry-After"), 64)
		return time.Duration(min(max(sec, 1), 60) * float64(time.Second)), err
	}
	return 0, err
}

var errNoURL = fmt.Errorf("not reachable")
