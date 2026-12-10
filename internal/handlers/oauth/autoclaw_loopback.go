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

// AutoClaw's OAuth client is registered with exactly one local redirect URI:
// http://localhost:18432/auth/callback-zai. The desktop client binds that port
// for the duration of a login. chat.z.ai rejects any other redirect URI at the
// authorize step ("Redirect URI not registered for this client"), so the
// gateway must bind the same port and path.
const (
	autoclawLoopbackHost    = "localhost"
	autoclawLoopbackPort    = 18432
	autoclawLoopbackPath    = "/auth/callback-zai"
	autoclawLoopbackTimeout = 5 * time.Minute
)

// autoclawLoopbackServer is the single loopback listener every concurrent
// AutoClaw login shares. It is reference counted: each authorize call takes a
// waiter, and the listener is closed only when the last waiter leaves — so a
// login whose redirect lands after an earlier login completed is still served,
// and the port is not held once no login needs it.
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

// start takes one waiter and binds the registered loopback port when no
// listener is up yet. The mutex is held across the bind so two concurrent
// authorize calls cannot both try to claim the port and one of them fail with
// "address already in use" against a listener this process already owns.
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

// release drops one waiter. The shared listener closes once the last waiter
// leaves — after its callback lands, or once the authorize call giving up
// releases it — so it never outlives the logins it serves and never dies
// while one is still in flight.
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

// stop closes the listener regardless of outstanding waiters. It is the idle
// backstop: a login whose callback never arrives cannot hold the port or a
// waiter forever.
func (s *autoclawLoopbackServer) stop() {
	s.mu.Lock()
	srv, idle := s.takeLocked()
	s.mu.Unlock()
	shutdownLoopback(srv, idle)
}

// takeLocked clears the running listener and its waiters, returning the parts
// that still need shutting down. The caller must hold s.mu and must not
// perform I/O while holding it.
func (s *autoclawLoopbackServer) takeLocked() (*http.Server, *time.Timer) {
	srv, idle := s.srv, s.idle
	s.srv, s.listener, s.idle = nil, nil, nil
	s.waiters = 0
	return srv, idle
}

// armIdleLocked restarts the idle window from the moment the most recent
// login started, so a pending login is never cut off mid-wait.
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

// ServeHTTP records the provider's redirect into the same relay the dashboard
// polls via /api/oauth/callback-result, then shows a completion page.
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
