package oauth

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"9router/proxy/internal/log"
)

const (
	autoclawLoopbackHost    = "localhost"
	autoclawLoopbackPort    = 18432
	autoclawLoopbackPath    = "/auth/callback-zai"
	autoclawLoopbackTimeout = 5 * time.Minute
)

type autoclawLoopbackServer struct {
	mu       sync.Mutex
	listener net.Listener
	srv      *http.Server
	store    *callbackRelay
	idle     *time.Timer
	waiters  int
	port     int
	idleFor  time.Duration
}

func newAutoclawLoopbackServer(store *callbackRelay, port int, idleFor time.Duration) *autoclawLoopbackServer {
	return &autoclawLoopbackServer{store: store, port: port, idleFor: idleFor}
}

var autoclawLoopback = newAutoclawLoopbackServer(defaultCallbackRelay, autoclawLoopbackPort, autoclawLoopbackTimeout)

func (s *autoclawLoopbackServer) start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waiters++
	if s.listener != nil {
		s.armIdleLocked()
		return nil
	}
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", s.addrLocked())
	if err != nil {
		s.waiters--
		return err
	}
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	s.listener = ln
	s.srv = srv
	s.armIdleLocked()

	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && serveErr != http.ErrServerClosed {
			log.Warn("oauth", "autoclaw loopback listener stopped", "err", serveErr.Error())
		}
	}()
	return nil
}

func (s *autoclawLoopbackServer) release() {
	s.mu.Lock()
	if s.waiters > 0 {
		s.waiters--
	}
	if s.waiters > 0 {
		s.mu.Unlock()
		return
	}
	srv, idle := s.takeLocked()
	s.mu.Unlock()
	shutdownLoopback(srv, idle)
}

func (s *autoclawLoopbackServer) stop() {
	s.mu.Lock()
	srv, idle := s.takeLocked()
	s.mu.Unlock()
	shutdownLoopback(srv, idle)
}

func (s *autoclawLoopbackServer) takeLocked() (*http.Server, *time.Timer) {
	srv, idle := s.srv, s.idle
	s.srv, s.listener, s.idle = nil, nil, nil
	s.waiters = 0
	return srv, idle
}

func (s *autoclawLoopbackServer) armIdleLocked() {
	if s.idle != nil {
		s.idle.Stop()
	}
	s.idle = time.AfterFunc(s.idleFor, s.stop)
}

func (s *autoclawLoopbackServer) addrLocked() string {
	return net.JoinHostPort(autoclawLoopbackHost, strconv.Itoa(s.port))
}

func shutdownLoopback(srv *http.Server, idle *time.Timer) {
	if idle != nil {
		idle.Stop()
	}
	if srv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		_ = srv.Close()
	}
}

func (s *autoclawLoopbackServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != autoclawLoopbackPath {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	state := q.Get("state")
	errCode := firstNonEmpty(q.Get("error"), q.Get("error_code"), q.Get("errorCode"))
	errDesc := firstNonEmpty(q.Get("error_description"), q.Get("error_desc"), q.Get("message"))
	raw := ""
	if errCode == "" {
		raw = extractCallbackRaw(q, r.URL.RawQuery)
	}
	if state != "" && (errCode != "" || raw != "") {
		s.store.record(state, raw, errCode, errDesc)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(`<!doctype html><html><body><p>AutoClaw authorization received. You can close this window and return to the dashboard.</p><script>window.close()</script></body></html>`))
	// One callback answers one waiter, not the shared listener: a concurrent
	// login must still be able to land its own redirect here.
	go s.release()
}
