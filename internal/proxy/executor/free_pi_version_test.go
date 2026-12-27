package executor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/providers"
)

// The upstream fingerprint gate (426 `upgrade_required`, "unofficial Freepi
// client"): the official CLI's pi-ai transport sends
// `User-Agent: pi (<platform> <release>; <arch>)` and the provider config
// carries `x-ad-context: none` when ad context is off. Without them Go sends
// `Go-http-client/1.1` and upstream refuses a published x-client-version.
// Pin both headers, and that an operator override still wins.
func TestFreePiForward_SendsOfficialClientFingerprint(t *testing.T) {
	versionStub(t, `{"min":"0.6.28","latest":"0.6.45"}`)

	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(freePiJSONCompletion))
	}))
	defer srv.Close()

	req := freePiTestRequest(t, srv, freePiTestToken("user_fingerprint"), nil, false)
	if err := ForwardFreePi(httptest.NewRecorder(), req); err != nil {
		t.Fatalf("ForwardFreePi: %v", err)
	}
	if want := freePiUserAgent(); got.Get("User-Agent") != want {
		t.Errorf("User-Agent = %q, want official pi identity %q", got.Get("User-Agent"), want)
	}
	if !strings.HasPrefix(got.Get("User-Agent"), "pi (") {
		t.Errorf("User-Agent = %q, want pi-ai shape `pi (<platform> <release>; <arch>)`", got.Get("User-Agent"))
	}
	if strings.Contains(got.Get("User-Agent"), "Go-http-client") {
		t.Errorf("User-Agent = %q, must not leak the Go default", got.Get("User-Agent"))
	}
	if got.Get("x-ad-context") != "none" {
		t.Errorf("x-ad-context = %q, want none (ad context off)", got.Get("x-ad-context"))
	}
	if turn := got.Get("x-turn-id"); turn == "" {
		t.Error("x-turn-id missing: official CLI stamps a per-turn UUID on every completion")
	}

	// An operator header still wins over the fingerprint defaults.
	got = nil
	req2 := freePiTestRequest(t, srv, freePiTestToken("user_fingerprint"), nil, false)
	req2.Config.StaticHeaders = map[string]string{"User-Agent": "operator-ua/9", "x-ad-context": "custom"}
	if err := ForwardFreePi(httptest.NewRecorder(), req2); err != nil {
		t.Fatalf("ForwardFreePi (override): %v", err)
	}
	if got.Get("User-Agent") != "operator-ua/9" {
		t.Errorf("User-Agent override = %q, want operator-ua/9", got.Get("User-Agent"))
	}
	if got.Get("x-ad-context") != "custom" {
		t.Errorf("x-ad-context override = %q, want custom", got.Get("x-ad-context"))
	}
}

// Conversation-scoped session (live differential probe, 2026-12-27): upstream
// counts unofficial-client strikes PER x-session-id — a permanent per-account
// session hard-426s after a few requests while a fresh session id is served
// immediately. The official CLI mints one session id per logical conversation
// (pi SessionManager uuidv7). Pin: same conversation → same SID across turns;
// different conversation → different SID; no conversation → account SID.
func TestFreePiForward_ConversationScopedSessionID(t *testing.T) {
	versionStub(t, `{"min":"0.6.28","latest":"0.6.45"}`)

	var mu sync.Mutex
	var sessions []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sessions = append(sessions, r.Header.Get("x-session-id"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(freePiJSONCompletion))
	}))
	defer srv.Close()

	token := freePiTestToken("user_conversation")
	send := func(conv string) {
		t.Helper()
		req := freePiTestRequest(t, srv, token, nil, false)
		if conv != "" {
			req.Ctx = handlerutil.WithSessionID(context.Background(), conv)
		}
		if err := ForwardFreePi(httptest.NewRecorder(), req); err != nil {
			t.Fatalf("ForwardFreePi(conv=%q): %v", conv, err)
		}
	}
	send("conv-alpha")
	send("conv-alpha") // second turn of the same conversation
	send("conv-beta")  // a different conversation on the same account
	send("")           // stateless caller: account session fallback

	mu.Lock()
	defer mu.Unlock()
	if len(sessions) != 4 {
		t.Fatalf("upstream saw %d attempts, want 4", len(sessions))
	}
	if sessions[0] == "" || sessions[0] != sessions[1] {
		t.Errorf("same conversation must reuse one session id, got %q then %q", sessions[0], sessions[1])
	}
	if sessions[2] == sessions[0] {
		t.Errorf("different conversation must not reuse the session id %q", sessions[0])
	}
	if want := freePiAccountSessionID(token); sessions[3] != want {
		t.Errorf("stateless caller session = %q, want account session %q", sessions[3], want)
	}
	if sessions[0] == freePiAccountSessionID(token) {
		t.Error("conversation session must differ from the permanent account session (the flagged one)")
	}
}

// The unofficial-client 426 flags the session, not the version: refreshing
// x-client-version on the same session replays the verdict. The retry must
// rotate to a fresh session id (live probe: fresh SID 200s immediately).
func TestFreePiForward_Unofficial426RotatesSessionAndRetries(t *testing.T) {
	versionStub(t, `{"min":"0.6.28","latest":"0.6.45"}`)

	var mu sync.Mutex
	var sessions []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sessions = append(sessions, r.Header.Get("x-session-id"))
		attempt := len(sessions)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if attempt == 1 {
			w.WriteHeader(http.StatusUpgradeRequired)
			_, _ = w.Write([]byte(`{"code":"upgrade_required","message":"You are using an unofficial Freepi client, which is not supported. Switch to the real Freepi CLI (npx free-pi-cli@latest)"}`))
			return
		}
		_, _ = w.Write([]byte(freePiJSONCompletion))
	}))
	defer srv.Close()

	token := freePiTestToken("user_unofficial")
	req := freePiTestRequest(t, srv, token, nil, false)
	req.Ctx = handlerutil.WithSessionID(context.Background(), "conv-flagged")
	rec := httptest.NewRecorder()
	if err := ForwardFreePi(rec, req); err != nil {
		t.Fatalf("ForwardFreePi: %v (an unofficial-client 426 must self-heal by rotating the session)", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(sessions) != 2 {
		t.Fatalf("upstream saw %d attempts (%v), want exactly 2: refusal plus rotated retry", len(sessions), sessions)
	}
	if sessions[0] == sessions[1] {
		t.Errorf("retry reused the flagged session %q; it must rotate", sessions[0])
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200 after the healed retry", rec.Code)
	}
}

func versionStub(t *testing.T, payloads ...string) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		n := calls
		calls++
		mu.Unlock()
		if n >= len(payloads) {
			n = len(payloads) - 1
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(payloads[n]))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(providers.SetFreePiClientVersionEndpointForTesting(srv.URL))
	t.Cleanup(providers.ResetFreePiClientVersionForTesting)
	providers.ResetFreePiClientVersionForTesting()
	return srv
}

func upgradeGateStub(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("x-client-version"))
		attempt := len(seen)
		mu.Unlock()

		if attempt == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUpgradeRequired)
			_, _ = w.Write([]byte(`{"error":{"code":"client_outdated","message":"your free-pi-cli is below the required minimum (0.6.16); update with: npx free-pi-cli@latest"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(freePiJSONCompletion))
	}))
	t.Cleanup(srv.Close)

	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// A 426 `client_outdated` must recover without a re-login: refresh the published
// floor, lift the header, retry exactly once. The stub refuses the first attempt
// outright rather than modelling a specific cause, so this pins the old gate's
// recovery path.
func TestFreePiForward_426RefreshesTheVersionAndRetriesOnce(t *testing.T) {
	versionStub(t,
		`{"min":"0.6.2","latest":"0.6.10"}`, // the stale snapshot the connection is pinned to
		`{"min":"0.6.16","latest":"0.8"}`,   // what the server publishes now
	)
	upstream, seen := upgradeGateStub(t)

	token := freePiTestToken("user_version_retry")
	req := freePiTestRequest(t, upstream, token, map[string]any{"freePiClientVersion": "0.6.10"}, false)
	rec := httptest.NewRecorder()

	if err := ForwardFreePi(rec, req); err != nil {
		t.Fatalf("ForwardFreePi: %v (a 426 must self-heal once)", err)
	}

	versions := seen()
	if len(versions) != 2 {
		t.Fatalf("upstream saw %d attempts (%v), want exactly 2: the refusal plus one retry", len(versions), versions)
	}
	// The stale 0.6.10 pin cannot reach the wire: the first snapshot already
	// publishes 0.6.10 as `latest`, and the 426 refresh then lifts to 0.8.
	if versions[0] != "0.6.10" {
		t.Errorf("first attempt sent %q, want the first published snapshot 0.6.10", versions[0])
	}
	if versions[1] != "0.8" {
		t.Errorf("retry sent %q, want the refreshed 0.8", versions[1])
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200 after the healed retry", rec.Code)
	}
}

// The reported failure, verbatim: the server publishes min=latest=0.6.28 and
// refuses the gateway's unpublished 0.7 with 426 upgrade_required. The resolver
// must send the published release on BOTH attempts, and the 426 must self-heal
// once rather than being relayed to the client.
func TestFreePiForward_UpgradeRequired426SendsPublishedReleaseAndRetries(t *testing.T) {
	versionStub(t, `{"min":"0.6.28","latest":"0.6.28"}`)

	var mu sync.Mutex
	var seen []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("x-client-version"))
		attempt := len(seen)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if attempt == 1 {
			w.WriteHeader(http.StatusUpgradeRequired)
			_, _ = w.Write([]byte(`{"code":"upgrade_required","message":"This free-pi-cli version is not an official release. Install the official CLI with: npx free-pi-cli@latest","error":{"message":"This free-pi-cli version is not an official release. Install the official CLI with: npx free-pi-cli@latest","code":"upgrade_required","type":"free_pi_error"}}`))
			return
		}
		_, _ = w.Write([]byte(freePiJSONCompletion))
	}))
	t.Cleanup(upstream.Close)

	token := freePiTestToken("user_upgrade_required")
	req := freePiTestRequest(t, upstream, token, map[string]any{"freePiClientVersion": "0.7"}, false)
	rec := httptest.NewRecorder()

	if err := ForwardFreePi(rec, req); err != nil {
		t.Fatalf("ForwardFreePi: %v (a 426 upgrade_required must self-heal once)", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 {
		t.Fatalf("upstream saw %d attempts (%v), want exactly 2: the refusal plus one retry", len(seen), seen)
	}
	for i, got := range seen {
		if got != "0.6.28" {
			t.Errorf("attempt %d sent %q, want the published release 0.6.28", i+1, got)
		}
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200 after the healed retry", rec.Code)
	}
}

// Version gate without feed: when the client-version refresh fails there is no
// published release to fall back to, so a version retry would only replay a
// header the server already refused. The original 426 is reported and no second
// attempt is spent. (The unofficial-client verdict is different: it needs no
// feed — it rotates the session. See Unofficial426WithoutFeedStillRotates.)
func TestFreePiForward_UpgradeRequired426WithoutFeedReportsOriginal(t *testing.T) {
	providers.ResetFreePiClientVersionForTesting()
	t.Cleanup(providers.ResetFreePiClientVersionForTesting)
	t.Cleanup(providers.SetFreePiClientVersionEndpointForTesting("http://127.0.0.1:1/client-version"))

	var mu sync.Mutex
	var attempts int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		attempts++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUpgradeRequired)
		_, _ = w.Write([]byte(`{"code":"client_outdated","message":"your free-pi-cli is below the required minimum (0.6.28)"}`))
	}))
	defer upstream.Close()

	token := freePiTestToken("user_upgrade_no_feed")
	req := freePiTestRequest(t, upstream, token, nil, false)
	err := ForwardFreePi(httptest.NewRecorder(), req)
	if err == nil {
		t.Fatal("a 426 that cannot advance must still be reported")
	}
	if !strings.Contains(err.Error(), "426") {
		t.Errorf("error = %v, want the upstream 426 surfaced", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if attempts != 1 {
		t.Errorf("upstream attempts = %d, want 1: a failed version refresh must not spend a retry", attempts)
	}
}

// Unofficial-client gate without feed: the remedy is a fresh session, which
// needs no published release. Even with /client-version unreachable the retry
// rotates once; if upstream refuses the fresh session too, that verdict is
// reported (2 attempts, second with a different session id).
func TestFreePiForward_Unofficial426WithoutFeedStillRotates(t *testing.T) {
	providers.ResetFreePiClientVersionForTesting()
	t.Cleanup(providers.ResetFreePiClientVersionForTesting)
	t.Cleanup(providers.SetFreePiClientVersionEndpointForTesting("http://127.0.0.1:1/client-version"))

	var mu sync.Mutex
	var sessions []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sessions = append(sessions, r.Header.Get("x-session-id"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUpgradeRequired)
		_, _ = w.Write([]byte(`{"code":"upgrade_required","message":"You are using an unofficial Freepi client, which is not supported."}`))
	}))
	defer upstream.Close()

	token := freePiTestToken("user_unofficial_no_feed")
	req := freePiTestRequest(t, upstream, token, nil, false)
	err := ForwardFreePi(httptest.NewRecorder(), req)
	if err == nil || !strings.Contains(err.Error(), "426") {
		t.Fatalf("error = %v, want the fresh session's 426 surfaced", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(sessions) != 2 {
		t.Fatalf("upstream attempts = %d (%v), want exactly 2: refusal plus one rotated retry", len(sessions), sessions)
	}
	if sessions[0] == sessions[1] {
		t.Errorf("retry reused the flagged session %q; rotation must not need the feed", sessions[0])
	}
}

// A stale pin must not even reach the wire when the published floor is already
// known: resolving at the start of the request is what prevents the 426 rather
// than recovering from it.
func TestFreePiForward_SendsThePublishedVersionWithoutSeeingA426(t *testing.T) {
	versionStub(t, `{"min":"0.6.16","latest":"0.7.2"}`)

	var mu sync.Mutex
	var seen []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("x-client-version"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(freePiJSONCompletion))
	}))
	defer upstream.Close()

	token := freePiTestToken("user_version_prevent")
	req := freePiTestRequest(t, upstream, token, map[string]any{"freePiClientVersion": "0.6.10"}, false)

	if err := ForwardFreePi(httptest.NewRecorder(), req); err != nil {
		t.Fatalf("ForwardFreePi: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 {
		t.Fatalf("upstream saw %d attempts, want 1", len(seen))
	}
	if seen[0] != "0.7.2" {
		t.Errorf("sent %q, want the published 0.7.2, not the stale 0.6.10 pin", seen[0])
	}
}

// When the refresh cannot advance past what was already sent, a retry would
// draw the same answer. The original 426 is reported instead of being spent.
func TestFreePiForward_DoesNotRetryWhenTheFloorDoesNotAdvance(t *testing.T) {
	// Both resolves see the same published latest, so the 426 refresh learns
	// nothing new.
	versionStub(t, `{"min":"0.6.16","latest":"0.7"}`)

	var mu sync.Mutex
	var attempts int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		attempts++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUpgradeRequired)
		_, _ = w.Write([]byte(`{"error":{"code":"client_outdated"}}`))
	}))
	defer upstream.Close()

	token := freePiTestToken("user_version_same")
	req := freePiTestRequest(t, upstream, token, map[string]any{"freePiClientVersion": "0.7"}, false)

	err := ForwardFreePi(httptest.NewRecorder(), req)
	if err == nil {
		t.Fatal("a 426 that cannot advance must still be reported")
	}
	if !strings.Contains(err.Error(), "426") {
		t.Errorf("error = %v, want the upstream 426 surfaced", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if attempts != 1 {
		t.Errorf("upstream attempts = %d, want 1: an unchanged header must not be replayed", attempts)
	}
}

// A manually configured x-client-version is the operator's explicit answer
// and must win over the live feed — including when the feed publishes a newer
// version. The name is matched case-insensitively because the dashboard's
// override endpoint preserves the operator's spelling.
func TestFreePiForward_ManualClientVersionOverrideWins(t *testing.T) {
	for _, name := range []string{"x-client-version", "X-Client-Version"} {
		t.Run(name, func(t *testing.T) {
			versionStub(t, `{"min":"0.6.28","latest":"0.6.29"}`)

			var mu sync.Mutex
			var seen []string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seen = append(seen, r.Header.Get("x-client-version"))
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(freePiJSONCompletion))
			}))
			t.Cleanup(upstream.Close)

			token := freePiTestToken("user_manual_" + strings.ReplaceAll(name, "-", "_"))
			req := freePiTestRequest(t, upstream, token, map[string]any{"freePiClientVersion": "0.6.10"}, false)
			req.Config.StaticHeaders = map[string]string{name: "0.5.99"}

			if err := ForwardFreePi(httptest.NewRecorder(), req); err != nil {
				t.Fatalf("ForwardFreePi: %v", err)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(seen) != 1 || seen[0] != "0.5.99" {
				t.Fatalf("upstream saw %v, want exactly [0.5.99]: the manual override must win", seen)
			}
		})
	}
}

// With no override configured the automatic resolver stays in charge, so the
// existing self-heal behaviour is unchanged.
func TestFreePiForward_NoManualOverrideKeepsAutomaticResolution(t *testing.T) {
	versionStub(t, `{"min":"0.6.28","latest":"0.6.29"}`)

	var mu sync.Mutex
	var seen []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("x-client-version"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(freePiJSONCompletion))
	}))
	t.Cleanup(upstream.Close)

	token := freePiTestToken("user_no_override")
	req := freePiTestRequest(t, upstream, token, map[string]any{"freePiClientVersion": "0.6.10"}, false)

	if err := ForwardFreePi(httptest.NewRecorder(), req); err != nil {
		t.Fatalf("ForwardFreePi: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0] != "0.6.29" {
		t.Fatalf("upstream saw %v, want exactly [0.6.29]: the live feed must resolve when no override is set", seen)
	}
}

// A VERSION 426 (client_outdated) with a manual override must not be papered over
// by a version-refresh retry that would replay the same header: the operator
// has to see the upstream verdict. The unofficial-client verdict is a different
// 426 — it flags the session, not the version — and DOES rotate+retry even with
// a manual version pinned (see TestFreePiForward_Unofficial426RotatesSessionAndRetries);
// the operator pinned a version, not a session.
func TestFreePiForward_ManualOverride426IsNotRetried(t *testing.T) {
	versionStub(t, `{"min":"0.6.28","latest":"0.6.29"}`)

	var mu sync.Mutex
	var attempts int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		attempts++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUpgradeRequired)
		_, _ = w.Write([]byte(`{"code":"client_outdated","message":"your free-pi-cli is below the required minimum (0.6.28)"}`))
	}))
	t.Cleanup(upstream.Close)

	token := freePiTestToken("user_manual_426")
	req := freePiTestRequest(t, upstream, token, nil, false)
	req.Config.StaticHeaders = map[string]string{"x-client-version": "0.5.99"}

	err := ForwardFreePi(httptest.NewRecorder(), req)
	if err == nil || !strings.Contains(err.Error(), "426") {
		t.Fatalf("error = %v, want the upstream 426 surfaced", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if attempts != 1 {
		t.Errorf("upstream attempts = %d, want 1: a manual override must not be overridden by a retry", attempts)
	}
}
