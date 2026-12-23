// demo runs galirl on this machine only, with a simulated phone that bonds
// two links and runs into trouble regularly.
//
//	go run ./dev/demo      then http://localhost:28088, password: demo-password
package main

import (
	"context"
	_ "embed"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"time"

	srt "github.com/datarhei/gosrt"
	"golang.org/x/crypto/bcrypt"

	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/config"
	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/server"
	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/srtla/srtlatest"
)

const srtlaAddr = "127.0.0.1:25000"

//go:embed obs.js
var obsJS []byte

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	dir, err := os.MkdirTemp("", "galirl-demo")
	must(err)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "galirl.toml")
	hash, err := bcrypt.GenerateFromPassword([]byte("demo-password"), bcrypt.DefaultCost)
	must(err)
	must(config.WriteNew(path, string(hash)))
	c, err := config.Read(path)
	must(err)
	c.Server.HTTP = "127.0.0.1:28088"
	c.Server.SRTLA, c.Server.SRT, c.Server.RTMP = srtlaAddr, "127.0.0.1:25001", "127.0.0.1:21935"
	// Fixed keys, so the bridge page can be opened by hand.
	c.Auth.BridgeToken, c.Auth.BotToken = "demo-bridge-token-0000", "demo-bot-token-000000"
	must(config.Save(path, c))
	srv := server.New(path)
	mux := http.NewServeMux()
	mux.Handle("/", srv)
	mux.HandleFunc("GET /demo-obs.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write(obsJS)
	})
	mux.HandleFunc("GET /demo-obs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><meta charset="utf-8"><p id="msg" hidden></p>` +
			`<script src="/demo-obs.js"></script><script src="/static/bridge.js"></script>`))
	})
	log.Print("Demo: http://localhost:28088  password: demo-password")
	log.Print("Fake OBS: http://localhost:28088/demo-obs#demo-bridge-token-0000")
	go phone(path)
	must(srv.Run(ctx, mux))
}

func phone(path string) {
	addr, err := net.ResolveUDPAddr("udp", srtlaAddr)
	must(err)
	for {
		must1 := func(err error) bool {
			if err != nil {
				log.Printf("demo: %v", err)
				time.Sleep(time.Second)
			}
			return err == nil
		}
		s, err := srtlatest.Start(addr, 2)
		if !must1(err) {
			continue
		}
		cfg := srt.DefaultConfig()
		c, err := config.Read(path) // the dashboard may have changed the key
		must(err)
		cfg.StreamId = c.Cameras[0].PublishKey
		conn, err := srt.Dial("srt", s.Addr(), cfg)
		if !must1(err) {
			s.Close()
			continue
		}
		var kbps atomic.Int64
		kbps.Store(6200)
		quit := make(chan struct{})
		go func() {
			b := make([]byte, 1316)
			var owed float64
			t := time.NewTicker(10 * time.Millisecond)
			defer t.Stop()
			for i := 0; ; i++ {
				select {
				case <-quit:
					return
				case <-t.C:
				}
				wobble := 1 + 0.12*float64((i/70)%5-2)/2
				for owed += float64(kbps.Load()) * wobble * 1.25; owed >= 1316; owed -= 1316 {
					if _, err := conn.Write(b); err != nil {
						return
					}
				}
			}
		}()
		time.Sleep(35 * time.Second)
		log.Print("demo: Wi-Fi drops out")
		s.Links[1].Down.Store(true)
		kbps.Store(3800)
		time.Sleep(12 * time.Second)
		log.Print("demo: poor reception")
		kbps.Store(550)
		time.Sleep(10 * time.Second)
		log.Print("demo: dead zone")
		close(quit)
		conn.Close()
		s.Close()
		time.Sleep(10 * time.Second)
	}
}
