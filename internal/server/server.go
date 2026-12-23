// Package server runs the app and restarts it when the dashboard changes the
// configuration.
package server

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/app"
	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/config"
	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/web"
)

type Server struct {
	path    string
	auth    *web.Auth
	handler atomic.Pointer[http.Handler]
	reload  chan struct{}
	mu      sync.Mutex // one change of the configuration at a time
}

func New(path string) *Server {
	return &Server{path: path, auth: web.NewAuth(), reload: make(chan struct{}, 1)}
}

// ServeHTTP passes requests to the current app.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h := s.handler.Load(); h != nil {
		(*h).ServeHTTP(w, r)
		return
	}
	w.Header().Set("Retry-After", "1")
	http.Error(w, "galirl is restarting", http.StatusServiceUnavailable)
}

// Update changes the configuration file and applies it with a restart.
func (s *Server) Update(change func(*config.Config) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := config.Read(s.path)
	if err != nil {
		return err
	}
	if err := change(&c); err != nil {
		return err
	}
	if err := config.Save(s.path, c); err != nil {
		return err
	}
	select {
	case s.reload <- struct{}{}:
	default:
	}
	return nil
}

// Run serves h until ctx ends. h is usually s itself.
func (s *Server) Run(ctx context.Context, h http.Handler) error {
	c, err := config.Load(s.path)
	if err != nil {
		return err
	}
	if st, err := os.Stat(s.path); err == nil && st.Mode().Perm()&0o007 != 0 {
		log.Printf("warning: %s can be read by every user, better: chmod 600", s.path)
	}
	// The dashboard port stays open during a restart.
	ln, err := net.Listen("tcp", c.Server.HTTP)
	if err != nil {
		return fmt.Errorf("dashboard: %w", err)
	}
	srv := httpServer(h)
	defer srv.Close()
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()
	log.Printf("dashboard: %s", ln.Addr())
	for {
		again, err := s.once(ctx, c, h, failed)
		if err != nil || !again {
			return err
		}
		log.Print("configuration changed, restarting")
		if c, err = config.Load(s.path); err != nil {
			return err
		}
	}
}

// once runs the app with one configuration. again asks for a restart.
func (s *Server) once(ctx context.Context, c config.Config, h http.Handler, failed <-chan error) (again bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var a *app.App
	// After a restart the ports may take a moment to become free.
	for try := 0; ; try++ {
		if a, err = app.New(c); err != nil {
			return false, err
		}
		if err = a.Listen(); err == nil {
			break
		}
		a.Ingest.Close()
		if try == 20 || ctx.Err() != nil {
			return false, err
		}
		time.Sleep(100 * time.Millisecond)
	}
	if c.Server.Domain != "" {
		stop := serveTLS(c, h)
		defer stop()
	}
	hd := web.New(a, s.auth, s.Update).Handler()
	s.handler.Store(&hd)
	defer s.handler.Store(nil)
	go a.Run(ctx)
	defer func() { cancel(); <-a.Done() }()
	select {
	case <-ctx.Done():
		return false, nil
	case err := <-failed:
		return false, err
	case <-s.reload:
		time.Sleep(200 * time.Millisecond) // let the answer reach the browser
		return true, nil
	}
}

// serveTLS adds HTTPS for the domain. A problem here must not take down the
// dashboard, or it could not be fixed there.
func serveTLS(c config.Config, h http.Handler) (stop func()) {
	ln, err := net.Listen("tcp", c.Server.HTTPS)
	if err != nil {
		log.Printf("https: %v", err)
		return func() {}
	}
	m := &autocert.Manager{
		Prompt: autocert.AcceptTOS, HostPolicy: autocert.HostWhitelist(c.Server.Domain),
		Cache: autocert.DirCache(filepath.Join(c.Server.DataDir, "certificates")),
	}
	srv := httpServer(h)
	srv.TLSConfig = m.TLSConfig()
	go func() { _ = srv.ServeTLS(ln, "", "") }()
	log.Printf("https: %s for %s", ln.Addr(), c.Server.Domain)
	return func() { srv.Close() }
}

func httpServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler: h, ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10,
	}
}
