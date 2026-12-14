package proxy

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/headerquota"
	"9router/proxy/internal/providers"
)

// antigravityBare429Body is the detail-free refusal the Antigravity backend
// answers when it flags the request content itself.
const antigravityBare429Body = `{"error":{"code":429,"message":"Resource exhausted","status":"RESOURCE_EXHAUSTED"}}`

func antigravityResetGuard(t *testing.T) {
	t.Helper()
	antigravity429GuardState.mu.Lock()
	antigravity429GuardState.refusals = make(map[string]antigravityRefusalEntry)
	antigravity429GuardState.mu.Unlock()
}

// The fingerprint keys "the same request to the same account": connection,
// model and request content. Per-call ids (requestId, sessionId, project) are
// left out so a client retry of the same body maps to the same key.
func TestAntigravityFingerprint_ContentScopedPerAccount(t *testing.T) {
	envelope := func(project, model, requestID, sessionID, contents string) []byte {
		return []byte(fmt.Sprintf(
			`{"project":%q,"model":%q,"requestId":%q,"request":{"sessionId":%q,"contents":%s}}`,
			project, model, requestID, sessionID, contents))
	}
	contents := `[{"role":"user","parts":[{"text":"hi"}]}]`

	base := antigravityFingerprintRequest("conn-1", envelope("proj-1", "gemini-3-flash", "agent/a/1/b/2", "-1", contents))
	if base == "" {
		t.Fatal("fingerprint of a valid envelope is empty")
	}
	same := antigravityFingerprintRequest("conn-1", envelope("proj-1", "gemini-3-flash", "agent/a/99/c/9", "-777", contents))
	if same != base {
		t.Errorf("per-call ids (requestId, sessionId) changed the key: %s vs %s", same, base)
	}
	otherProject := antigravityFingerprintRequest("conn-1", envelope("proj-2", "gemini-3-flash", "agent/a/1/b/2", "-1", contents))
	if otherProject != base {
		t.Errorf("project changed the key: %s vs %s (the block follows request content)", otherProject, base)
	}
	otherAccount := antigravityFingerprintRequest("conn-2", envelope("proj-1", "gemini-3-flash", "agent/a/1/b/2", "-1", contents))
	if otherAccount == base {
		t.Error("a different account must not share the key")
	}
	otherModel := antigravityFingerprintRequest("conn-1", envelope("proj-1", "gemini-3-pro", "agent/a/1/b/2", "-1", contents))
	if otherModel == base {
		t.Error("a different model must not share the key")
	}
	otherContents := antigravityFingerprintRequest("conn-1", envelope("proj-1", "gemini-3-flash", "agent/a/1/b/2", "-1", `[{"role":"user","parts":[{"text":"other"}]}]`))
	if otherContents == base {
		t.Error("different contents must not share the key")
	}
}

// A spent request is blocked with an escalating delay: no upstream hint means
// 2 min, doubling per repeat inside the strike window, capped at 30 min; a
// stated retry hint is honoured (and capped) instead.
func TestAntigravityRefusal_EscalatingBlockAndReplay(t *testing.T) {
	antigravityResetGuard(t)

	antigravityRemember429Refusal("k", 0)
	first, ok := antigravityActive429Refusal("k")
	if !ok {
		t.Fatal("refusal not active right after it was remembered")
	}
	if first.Strikes != 1 {
		t.Errorf("strikes = %d, want 1", first.Strikes)
	}
	if first.RemainingMS < 100_000 || first.RemainingMS > 120_000 {
		t.Errorf("remaining = %dms, want ~120000ms (2 min base)", first.RemainingMS)
	}

	antigravityRemember429Refusal("k", 0)
	second, ok := antigravityActive429Refusal("k")
	if !ok || second.Strikes != 2 {
		t.Fatalf("second strike = %+v (ok=%v), want strikes 2", second, ok)
	}
	if second.RemainingMS < 220_000 || second.RemainingMS > 240_000 {
		t.Errorf("remaining = %dms, want ~240000ms (doubled block)", second.RemainingMS)
	}

	antigravityRemember429Refusal("hint", 5_000)
	hinted, ok := antigravityActive429Refusal("hint")
	if !ok || hinted.RemainingMS < 4_000 || hinted.RemainingMS > 5_000 {
		t.Errorf("hinted refusal = %+v (ok=%v), want ~5000ms", hinted, ok)
	}
	antigravityRemember429Refusal("capped", 31*60*1000)
	capped, ok := antigravityActive429Refusal("capped")
	if !ok || capped.RemainingMS > 30*60*1000 {
		t.Errorf("capped refusal = %+v (ok=%v), want at most 1800000ms", capped, ok)
	}

	body := antigravityRefusalReplayBody(first)
	if !strings.Contains(string(body), antigravityRefusalReplayMarker) {
		t.Errorf("replay body %s does not carry the replay marker", body)
	}
	var envelope struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("replay body is not the Google error shape: %v (%s)", err, body)
	}
	if envelope.Error.Code != http.StatusTooManyRequests || envelope.Error.Status != "RESOURCE_EXHAUSTED" {
		t.Errorf("replay envelope = %+v, want code 429 / RESOURCE_EXHAUSTED", envelope.Error)
	}
	if !strings.Contains(envelope.Error.Message, "for another") {
		t.Errorf("replay message %q must state the remaining block", envelope.Error.Message)
	}
}

func TestAntigravityRetryAfterHint(t *testing.T) {
	h := http.Header{}
	if got := antigravityRetryAfterHintMS(h); got != 0 {
		t.Errorf("absent Retry-After = %d, want 0", got)
	}
	h.Set("Retry-After", "30")
	if got := antigravityRetryAfterHintMS(h); got != 30_000 {
		t.Errorf("Retry-After: 30 = %d, want 30000", got)
	}
	h.Set("Retry-After", "Wed, 21 Oct 2015 07:28:00 GMT")
	if got := antigravityRetryAfterHintMS(h); got != 0 {
		t.Errorf("HTTP-date Retry-After = %d, want 0 (seconds form only)", got)
	}
}

// ANTIGRAVITY_MAX_429_ATTEMPTS: upstream 429s tolerated per request, 1..12,
// default 2 (the call plus one retry).
func TestAntigravity429AttemptBudget_EnvClamp(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want int
	}{
		{"", 2},
		{"0", 2},
		{"abc", 2},
		{"1", 1},
		{"5", 5},
		{"99", 12},
	} {
		t.Setenv("ANTIGRAVITY_MAX_429_ATTEMPTS", tc.raw)
		if got := antigravity429AttemptBudget(); got != tc.want {
			t.Errorf("ANTIGRAVITY_MAX_429_ATTEMPTS=%q -> %d, want %d", tc.raw, got, tc.want)
		}
	}
}

func TestAntigravity429Budget_Spend(t *testing.T) {
	b := antigravity429Budget{max: 2}
	if !b.spend() {
		t.Error("first 429 must allow the one retry (count 1 < max 2)")
	}
	if b.spend() {
		t.Error("second 429 must exhaust the budget (count 2 == max 2)")
	}
	one := antigravity429Budget{max: 1}
	if one.spend() {
		t.Error("max 1 must forbid any retry")
	}
}

// A bare 429 spends the request's budget and is remembered, so the identical
// re-send is answered locally: zero upstream calls, a request-scoped
// (Local) refusal, and no account cooldown.
func TestForwardGemini_IdenticalResendAfterBare429AnsweredLocally(t *testing.T) {
	antigravityResetGuard(t)
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, antigravityBare429Body)
	}))
	defer srv.Close()

	cfg := &providers.ProviderConfig{BaseURL: srv.URL}
	body := `{"model":"gemini-3-flash","messages":[{"role":"system","content":"You are a helpful assistant."},{"role":"user","content":"hello"}]}`
	ctx := headerquota.WithConnectionID(context.Background(), "conn-replay")

	resp, err := ForwardGemini(ctx, srv.Client(), cfg, "ya29.fake", body, false, "proj-1", "gemini-3-flash", "")
	if err == nil {
		resp.Body.Close()
		t.Fatal("ForwardGemini() error = nil, want the upstream 429")
	}
	var ue *UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("first call error = %v, want *UpstreamError 429", err)
	}
	if hits.Load() != 2 {
		t.Errorf("upstream hits = %d, want 2 (the call plus one re-send)", hits.Load())
	}

	// The identical re-send must not reach Google again.
	resp2, err2 := ForwardGemini(ctx, srv.Client(), cfg, "ya29.fake", body, false, "proj-1", "gemini-3-flash", "")
	if err2 == nil {
		resp2.Body.Close()
		t.Fatal("ForwardGemini() replay error = nil, want a local refusal")
	}
	var ue2 *UpstreamError
	if !errors.As(err2, &ue2) {
		t.Fatalf("replay error type = %T, want *UpstreamError", err2)
	}
	if !ue2.Local {
		t.Error("replay must be Local: no account was exercised, so none may be cooled")
	}
	if ue2.StatusCode != http.StatusBadRequest {
		t.Errorf("replay status = %d, want 400 (request-scoped verdict, like upstream parseError)", ue2.StatusCode)
	}
	if !strings.Contains(string(ue2.Body), antigravityRefusalReplayMarker) {
		t.Errorf("replay body %s does not carry the replay marker", ue2.Body)
	}
	if hits.Load() != 2 {
		t.Errorf("upstream hits = %d after the re-send, want 2 (zero new upstream calls)", hits.Load())
	}
}

// The budget bounds the in-lane re-sends: with a max of 1 the first 429 goes
// straight back to the caller.
func TestForwardGemini_Bare429BudgetCapStopsRetry(t *testing.T) {
	antigravityResetGuard(t)
	t.Setenv("ANTIGRAVITY_MAX_429_ATTEMPTS", "1")
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, antigravityBare429Body)
	}))
	defer srv.Close()

	cfg := &providers.ProviderConfig{BaseURL: srv.URL}
	body := `{"model":"gemini-3-flash","messages":[{"role":"system","content":"sys"},{"role":"user","content":"hello"}]}`
	ctx := headerquota.WithConnectionID(context.Background(), "conn-budget")

	resp, err := ForwardGemini(ctx, srv.Client(), cfg, "ya29.fake", body, false, "proj-1", "gemini-3-flash", "")
	if err == nil {
		resp.Body.Close()
		t.Fatal("ForwardGemini() error = nil, want the upstream 429")
	}
	var ue *UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("error = %v, want *UpstreamError 429", err)
	}
	if hits.Load() != 1 {
		t.Errorf("upstream hits = %d, want 1 (budget exhausted by the first 429)", hits.Load())
	}
}

// An explicit quota 429 is a verdict about the account, not the request
// content: it must not create a refusal block, so the identical re-send still
// goes upstream.
func TestForwardGemini_ExplicitQuota429LeavesNoRefusal(t *testing.T) {
	antigravityResetGuard(t)
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"code":429,"message":"Quota exhausted","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"QUOTA_EXHAUSTED"}]}}`)
	}))
	defer srv.Close()

	cfg := &providers.ProviderConfig{BaseURL: srv.URL}
	body := `{"model":"gemini-3-flash","messages":[{"role":"system","content":"sys"},{"role":"user","content":"hello"}]}`
	ctx := headerquota.WithConnectionID(context.Background(), "conn-quota")

	for i := 0; i < 2; i++ {
		resp, err := ForwardGemini(ctx, srv.Client(), cfg, "ya29.fake", body, false, "proj-1", "gemini-3-flash", "")
		if err == nil {
			resp.Body.Close()
			t.Fatalf("call %d error = nil, want the upstream 429", i+1)
		}
		var ue *UpstreamError
		if !errors.As(err, &ue) || ue.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("call %d error = %v, want *UpstreamError 429", i+1, err)
		}
		if ue.Local {
			t.Fatalf("call %d must not be served from a local refusal", i+1)
		}
	}
	if hits.Load() != 2 {
		t.Errorf("upstream hits = %d, want 2 (no refusal block for an explicit quota 429)", hits.Load())
	}
}

// The guard is Antigravity-lane only: gemini-cli keeps its own behaviour.
func TestForwardGemini_GeminiCLIUnaffectedByRefusalReplay(t *testing.T) {
	antigravityResetGuard(t)
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, antigravityBare429Body)
	}))
	defer srv.Close()

	cfg := &providers.ProviderConfig{BaseURL: srv.URL + "/v1internal", Format: "gemini-cli"}
	body := `{"model":"gemini-3-flash","messages":[{"role":"user","content":"hello"}]}`
	ctx := headerquota.WithConnectionID(context.Background(), "conn-cli")

	for i := 0; i < 2; i++ {
		resp, err := ForwardGemini(ctx, srv.Client(), cfg, "ya29.fake", body, false, "proj-1", "gemini-3-flash", "")
		if err == nil {
			resp.Body.Close()
			t.Fatalf("call %d error = nil, want the upstream 429", i+1)
		}
		var ue *UpstreamError
		if !errors.As(err, &ue) || ue.StatusCode != http.StatusTooManyRequests || ue.Local {
			t.Fatalf("call %d error = %v, want a plain upstream 429", i+1, err)
		}
	}
	if hits.Load() != 2 {
		t.Errorf("upstream hits = %d, want 2 (gemini-cli is outside the guard)", hits.Load())
	}
}

// Guard against a slow leak: the in-memory refusal map is capped.
func TestAntigravityRefusal_MemoryCap(t *testing.T) {
	antigravityResetGuard(t)
	for i := 0; i < antigravityRefusalMaxEntries+20; i++ {
		antigravityRemember429Refusal(fmt.Sprintf("key-%d", i), 60_000)
	}
	antigravity429GuardState.mu.Lock()
	size := len(antigravity429GuardState.refusals)
	antigravity429GuardState.mu.Unlock()
	if size > antigravityRefusalMaxEntries {
		t.Errorf("refusal map size = %d, want at most %d", size, antigravityRefusalMaxEntries)
	}
}
