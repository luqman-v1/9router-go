package chat

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestAntigravityOnboards_WhenLoadCodeAssistRefused pins upstream 1b08e9ad:
// an account that never signed in to the Antigravity IDE gets loadCodeAssist
// refused, and the request path must run onboardUser instead of failing the
// request with "no project ID".
func TestAntigravityOnboards_WhenLoadCodeAssistRefused(t *testing.T) {
	cases := []struct {
		name       string
		loadStatus int
		loadBody   string
	}{
		{name: "403 permission denied", loadStatus: http.StatusForbidden, loadBody: `{"error":{"status":"PERMISSION_DENIED"}}`},
		{name: "500 server error", loadStatus: http.StatusInternalServerError, loadBody: ``},
		{name: "unparseable 200 body", loadStatus: http.StatusOK, loadBody: `not json`},
	}

	oldDelay := antigravityProbeDelay
	antigravityProbeDelay = time.Millisecond
	defer func() { antigravityProbeDelay = oldDelay }()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var onboardHits int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "loadCodeAssist") {
					w.WriteHeader(tc.loadStatus)
					_, _ = w.Write([]byte(tc.loadBody))
					return
				}
				atomic.AddInt32(&onboardHits, 1)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"done":true,"response":{"cloudaicompanionProject":{"id":"proj-auto"}}}`))
			}))
			defer srv.Close()

			oldL, oldO := loadCodeAssistURL, onboardUserURL
			loadCodeAssistURL, onboardUserURL = srv.URL+"/loadCodeAssist", srv.URL+"/onboardUser"
			defer func() { loadCodeAssistURL, onboardUserURL = oldL, oldO }()

			pid, auth, noProj := fetchAntigravityProjectID(context.Background(), srv.Client(), "test-token", nil)
			if pid != "proj-auto" {
				t.Fatalf("pid = %q, want %q — a refused loadCodeAssist must still onboard", pid, "proj-auto")
			}
			if auth || noProj {
				t.Fatalf("authFailed = %v, noProject = %v; want both false", auth, noProj)
			}
			if got := atomic.LoadInt32(&onboardHits); got != 1 {
				t.Fatalf("onboardUser hits = %d, want 1", got)
			}
		})
	}
}

// TestAntigravityOnboards_WhenLoadCodeAssistTransportFails covers the network
// failure shape of the same rule: the connection itself is refused, so there
// is no status to classify at all.
func TestAntigravityOnboards_WhenLoadCodeAssistTransportFails(t *testing.T) {
	oldDelay := antigravityProbeDelay
	antigravityProbeDelay = time.Millisecond
	defer func() { antigravityProbeDelay = oldDelay }()

	var onboardHits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&onboardHits, 1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"done":true,"response":{"cloudaicompanionProject":{"id":"proj-transport"}}}`))
	}))
	defer srv.Close()

	oldL, oldO := loadCodeAssistURL, onboardUserURL
	loadCodeAssistURL, onboardUserURL = "http://127.0.0.1:1/loadCodeAssist", srv.URL+"/onboardUser"
	defer func() { loadCodeAssistURL, onboardUserURL = oldL, oldO }()

	pid, auth, noProj := fetchAntigravityProjectID(context.Background(), srv.Client(), "test-token", nil)
	if pid != "proj-transport" {
		t.Fatalf("pid = %q, want %q — a transport-failed loadCodeAssist must still onboard", pid, "proj-transport")
	}
	if auth || noProj {
		t.Fatalf("authFailed = %v, noProject = %v; want both false", auth, noProj)
	}
	if got := atomic.LoadInt32(&onboardHits); got != 1 {
		t.Fatalf("onboardUser hits = %d, want 1", got)
	}
}

// TestAntigravityOnboardUser_SendsTierIDKey pins the exact onboarding call:
// upstream 1b08e9ad spells the body field tier_id, not tierId.
func TestAntigravityOnboardUser_SendsTierIDKey(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "loadCodeAssist") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"allowedTiers":[{"id":"standard-tier","isDefault":true}]}`))
			return
		}
		_ = json.Unmarshal(mustReadAll(r.Body), &gotBody)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"done":true,"response":{"cloudaicompanionProject":{"id":"proj-tier"}}}`))
	}))
	defer srv.Close()

	oldL, oldO := loadCodeAssistURL, onboardUserURL
	loadCodeAssistURL, onboardUserURL = srv.URL+"/loadCodeAssist", srv.URL+"/onboardUser"
	defer func() { loadCodeAssistURL, onboardUserURL = oldL, oldO }()

	pid, auth, noProj := fetchAntigravityProjectID(context.Background(), srv.Client(), "test-token", nil)
	if pid != "proj-tier" || auth || noProj {
		t.Fatalf("unexpected result: pid=%q, auth=%v, noProj=%v", pid, auth, noProj)
	}
	if got, ok := gotBody["tier_id"]; !ok {
		t.Fatalf("onboardUser body has no tier_id key: %v", gotBody)
	} else if got != "standard-tier" {
		t.Fatalf("tier_id = %v, want standard-tier", got)
	}
	if _, ok := gotBody["tierId"]; ok {
		t.Fatalf("onboardUser body still carries the legacy tierId key: %v", gotBody)
	}
}

// TestAntigravityOnboardUser_AttemptTimeout pins the per-attempt budget: a
// stalled onboardUser operation must be abandoned inside the attempt timeout
// and retried, never read as success and never held open past the budget.
func TestAntigravityOnboardUser_AttemptTimeout(t *testing.T) {
	// ONBOARD_TIMEOUT_MS is the shared per-attempt budget upstream 1b08e9ad
	// introduced; base ignores it, so this stays a behavioural RED.
	t.Setenv("ONBOARD_TIMEOUT_MS", "50")
	oldDelay := antigravityProbeDelay
	antigravityProbeDelay = time.Millisecond
	defer func() { antigravityProbeDelay = oldDelay }()

	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "loadCodeAssist") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"allowedTiers":[{"id":"standard-tier","isDefault":true}]}`))
			return
		}
		atomic.AddInt32(&hits, 1)
		// Slower than the 50ms attempt budget: the response must never land.
		time.Sleep(500 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"done":true,"response":{"cloudaicompanionProject":{"id":"proj-slow"}}}`))
	}))
	defer srv.Close()

	oldL, oldO := loadCodeAssistURL, onboardUserURL
	loadCodeAssistURL, onboardUserURL = srv.URL+"/loadCodeAssist", srv.URL+"/onboardUser"
	defer func() { loadCodeAssistURL, onboardUserURL = oldL, oldO }()

	start := time.Now()
	pid, auth, noProj := fetchAntigravityProjectID(context.Background(), srv.Client(), "test-token", nil)
	elapsed := time.Since(start)
	if pid != "" {
		t.Fatalf("pid = %q, want empty — a timed-out attempt must not be read as success", pid)
	}
	if auth {
		t.Fatal("authFailed = true, want false — a stalled operation is not a token rejection")
	}
	// loadCodeAssist already answered 200 with no project, so the no-project
	// verdict sticks even when every onboarding attempt times out.
	if !noProj {
		t.Fatal("noProject = false, want true — the clean 200-empty loadCodeAssist already proved it")
	}
	if got, want := atomic.LoadInt32(&hits), int32(getOnboardMaxAttempts()); got != want {
		t.Fatalf("onboardUser hits = %d, want %d attempts", got, want)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("onboarding took %v; a stalled attempt must be abandoned at the attempt timeout", elapsed)
	}
}

// TestAntigravityOnboardUser_RefusalIsTerminal pins upstream 1b08e9ad's
// failure handling: a refusal (Google requiring a user-supplied GCP project)
// will not change on a retry, so it settles in one pass as the definitive
// no-project verdict instead of burning every attempt.
func TestAntigravityOnboardUser_RefusalIsTerminal(t *testing.T) {
	oldDelay := antigravityProbeDelay
	antigravityProbeDelay = time.Millisecond
	defer func() { antigravityProbeDelay = oldDelay }()

	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "loadCodeAssist") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"allowedTiers":[{"id":"standard-tier","isDefault":true}]}`))
			return
		}
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"status":"FAILED_PRECONDITION"}}`))
	}))
	defer srv.Close()

	oldL, oldO := loadCodeAssistURL, onboardUserURL
	loadCodeAssistURL, onboardUserURL = srv.URL+"/loadCodeAssist", srv.URL+"/onboardUser"
	defer func() { loadCodeAssistURL, onboardUserURL = oldL, oldO }()

	pid, auth, noProj := fetchAntigravityProjectID(context.Background(), srv.Client(), "test-token", nil)
	if pid != "" || auth {
		t.Fatalf("pid = %q, authFailed = %v; want empty and false", pid, auth)
	}
	if !noProj {
		t.Fatal("noProject = false, want true — a terminal refusal is the definitive no-project verdict")
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("onboardUser hits = %d, want 1 — a refusal must not be retried", got)
	}
}

// TestAntigravityOnboardUser_FailuresAreTypedAndBounded pins the retryable
// failure handling: a rejected token propagates as authFailed in one pass, a
// rate limit or server error stays transient and exhausts the bounded attempt
// budget without looping. The clean 200-empty loadCodeAssist already proved
// the account has no project, so noProject stays true in every row.
func TestAntigravityOnboardUser_FailuresAreTypedAndBounded(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		wantAuth   bool
		wantNoProj bool
		wantHits   int32
	}{
		{name: "token rejected", status: http.StatusUnauthorized, wantAuth: true, wantNoProj: true, wantHits: 1},
		{name: "rate limited", status: http.StatusTooManyRequests, wantNoProj: true, wantHits: int32(getOnboardMaxAttempts())},
		{name: "server error", status: http.StatusInternalServerError, wantNoProj: true, wantHits: int32(getOnboardMaxAttempts())},
	}

	oldDelay := antigravityProbeDelay
	antigravityProbeDelay = time.Millisecond
	defer func() { antigravityProbeDelay = oldDelay }()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "loadCodeAssist") {
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"allowedTiers":[{"id":"standard-tier","isDefault":true}]}`))
					return
				}
				atomic.AddInt32(&hits, 1)
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()

			oldL, oldO := loadCodeAssistURL, onboardUserURL
			loadCodeAssistURL, onboardUserURL = srv.URL+"/loadCodeAssist", srv.URL+"/onboardUser"
			defer func() { loadCodeAssistURL, onboardUserURL = oldL, oldO }()

			pid, auth, noProj := fetchAntigravityProjectID(context.Background(), srv.Client(), "test-token", nil)
			if pid != "" {
				t.Fatalf("pid = %q, want empty", pid)
			}
			if auth != tc.wantAuth {
				t.Fatalf("authFailed = %v, want %v", auth, tc.wantAuth)
			}
			if noProj != tc.wantNoProj {
				t.Fatalf("noProject = %v, want %v", noProj, tc.wantNoProj)
			}
			if got := atomic.LoadInt32(&hits); got != tc.wantHits {
				t.Fatalf("onboardUser hits = %d, want %d", got, tc.wantHits)
			}
		})
	}
}
