package oauth

import (
	"net/http"
	"testing"
	"time"
)

// The regression cases bind their own server on an ephemeral port: the
// listener's lifetime rules do not depend on the registered 18432 port, and a
// live AutoClaw2 desktop daemon holding it would fail the suite for a reason
// unrelated to what is under test. port 0 asks the kernel for a free port.
func newTestLoopbackServer(idleFor time.Duration) *autoclawLoopbackServer {
	return newAutoclawLoopbackServer(newCallbackRelay(), 0, idleFor)
}

func loopbackAddr(t *testing.T, s *autoclawLoopbackServer) string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener == nil {
		return ""
	}
	return s.listener.Addr().String()
}

func waitListenerDown(t *testing.T, s *autoclawLoopbackServer) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if loopbackAddr(t, s) == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("loopback listener still bound at %s after the last waiter left", loopbackAddr(t, s))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func loopbackCallback(t *testing.T, addr, state string) int {
	t.Helper()
	resp, err := http.Get("http://" + addr + autoclawLoopbackPath + "?state=" + state + "&code=code-" + state)
	if err != nil {
		t.Fatalf("callback for %s: %v", state, err)
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode
}

// The issue: one shared listener stopped on the first callback, so a second
// login started while the first was still pending had its provider redirect
// refused. Both callbacks must land and be relayed to the dashboard poller.
func TestAutoclawLoopbackServesConcurrentLogins(t *testing.T) {
	s := newTestLoopbackServer(time.Minute)
	if err := s.start(); err != nil {
		t.Fatalf("start first login: %v", err)
	}
	if err := s.start(); err != nil {
		t.Fatalf("start second login: %v", err)
	}
	addr := loopbackAddr(t, s)
	if addr == "" {
		t.Fatal("no loopback listener bound")
	}

	if code := loopbackCallback(t, addr, "login-a"); code != http.StatusOK {
		t.Fatalf("first callback status = %d, want 200", code)
	}
	if _, ok := s.store.take("login-a"); !ok {
		t.Error("first callback was not relayed for the dashboard poller")
	}

	// The window the reproducer uses: long enough for the deferred handler
	// work to have run, short enough that the second login is still pending.
	time.Sleep(300 * time.Millisecond)

	if code := loopbackCallback(t, addr, "login-b"); code != http.StatusOK {
		t.Fatalf("second callback status = %d, want 200", code)
	}
	if _, ok := s.store.take("login-b"); !ok {
		t.Error("second callback was not relayed for the dashboard poller")
	}

	waitListenerDown(t, s)
}

// The reference count is the lifetime contract: one waiter cannot close the
// listener, and the last one out does.
func TestAutoclawLoopbackStopsWhenLastWaiterLeaves(t *testing.T) {
	s := newTestLoopbackServer(time.Minute)
	for i := 0; i < 2; i++ {
		if err := s.start(); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
	}
	s.release()
	if addr := loopbackAddr(t, s); addr == "" {
		t.Fatal("listener dropped while a login was still in flight")
	}

	s.release()
	waitListenerDown(t, s)

	s.mu.Lock()
	waiters := s.waiters
	s.mu.Unlock()
	if waiters != 0 {
		t.Errorf("waiters = %d after the last login left, want 0", waiters)
	}
}

// A login the operator abandons — the browser tab closed before the provider
// redirected — must not hold the port or a waiter forever: the idle backstop
// releases it and a retry rebinds.
func TestAutoclawLoopbackUnansweredCallbackReleasesPort(t *testing.T) {
	const idleFor = 100 * time.Millisecond
	s := newTestLoopbackServer(idleFor)
	if err := s.start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	addr := loopbackAddr(t, s)
	if addr == "" {
		t.Fatal("no loopback listener bound")
	}

	waitListenerDown(t, s)

	s.mu.Lock()
	waiters := s.waiters
	s.mu.Unlock()
	if waiters != 0 {
		t.Errorf("waiters = %d after the idle window, want 0", waiters)
	}
	if err := s.start(); err != nil {
		t.Fatalf("retry start: %v", err)
	}
	if loopbackAddr(t, s) == "" {
		t.Error("a login started after the idle window did not rebind the port")
	}
}
