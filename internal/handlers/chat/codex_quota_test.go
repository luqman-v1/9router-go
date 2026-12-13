package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"9router/proxy/internal/codexquota"
	"9router/proxy/internal/models"
)

func TestNoteCodexQuotaError_CachesUsageLimitReached(t *testing.T) {
	ClearCodexQuotaCache()
	t.Cleanup(ClearCodexQuotaCache)

	reset := time.Now().UTC().Add(90 * time.Minute).Truncate(time.Second)
	body := codexResetBody(t, reset)

	if IsCodexConnectionExhausted("conn-1") {
		t.Fatal("a fresh connection must not be exhausted")
	}

	got := NoteCodexQuotaError("conn-1", http.StatusTooManyRequests, body)
	if got == nil {
		t.Fatal("expected a reset time from a usage_limit_reached body")
	}
	if !got.Equal(reset) {
		t.Errorf("reset = %v, want %v", got, reset)
	}
	if !IsCodexConnectionExhausted("conn-1") {
		t.Error("expected the connection to be exhausted until reset")
	}
	// Codex quota is account-level, so the block must not depend on a model.
	if !IsCodexConnectionExhausted("conn-1") {
		t.Error("expected an account-level block")
	}
}

func TestNoteCodexQuotaError_IgnoresNonQuota429(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{
			name:   "generic 429 without the marker",
			status: http.StatusTooManyRequests,
			body:   `{"error":{"type":"rate_limit_error","message":"Too many requests"}}`,
		},
		{
			name:   "429 with a past reset",
			status: http.StatusTooManyRequests,
			body:   `{"error":{"type":"usage_limit_reached","resets_at":1000000000}}`,
		},
		{
			name:   "429 with no reset at all",
			status: http.StatusTooManyRequests,
			body:   `{"error":{"type":"usage_limit_reached","message":"slow down"}}`,
		},
		{
			name:   "403 is not a quota signal",
			status: http.StatusForbidden,
			body:   `{"error":{"type":"usage_limit_reached","resets_at":4102444800}}`,
		},
		{
			name:   "malformed body",
			status: http.StatusTooManyRequests,
			body:   `not json`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ClearCodexQuotaCache()
			t.Cleanup(ClearCodexQuotaCache)

			if got := NoteCodexQuotaError("conn-x", tt.status, []byte(tt.body)); got != nil {
				t.Errorf("expected no cached reset, got %v", got)
			}
			if IsCodexConnectionExhausted("conn-x") {
				t.Error("must not block the connection on a non-quota 429")
			}
		})
	}
}

func TestNoteCodexQuotaError_ResetsInSeconds(t *testing.T) {
	ClearCodexQuotaCache()
	t.Cleanup(ClearCodexQuotaCache)

	got := NoteCodexQuotaError("conn-rel", http.StatusTooManyRequests,
		[]byte(`{"error":{"type":"usage_limit_reached","resets_in_seconds":3600}}`))
	if got == nil {
		t.Fatal("expected a reset from resets_in_seconds")
	}
	delta := time.Until(*got)
	if delta < 55*time.Minute || delta > 65*time.Minute {
		t.Errorf("reset in %v, want roughly 1h", delta)
	}
}

func TestIsCodexConnectionExhausted_WeeklyWindowBlocksToo(t *testing.T) {
	ClearCodexQuotaCache()
	t.Cleanup(ClearCodexQuotaCache)

	codexQuotaMu.Lock()
	codexQuotaCache["conn-week"] = CodexConnectionQuota{
		Session:    CodexQuotaWindow{RemainingPercentage: 80, ResetAt: time.Now().UTC().Add(time.Hour)},
		HasSession: true,
		Weekly:     CodexQuotaWindow{RemainingPercentage: 0, ResetAt: time.Now().UTC().Add(3 * 24 * time.Hour)},
		HasWeekly:  true,
	}
	codexQuotaMu.Unlock()

	if !IsCodexConnectionExhausted("conn-week") {
		t.Error("an exhausted 7d window must block the account even when 5h is healthy")
	}
}

func TestIsCodexConnectionExhausted_PastResetDoesNotBlock(t *testing.T) {
	ClearCodexQuotaCache()
	t.Cleanup(ClearCodexQuotaCache)

	codexQuotaMu.Lock()
	codexQuotaCache["conn-old"] = CodexConnectionQuota{
		Session:    CodexQuotaWindow{RemainingPercentage: 0, ResetAt: time.Now().UTC().Add(-time.Minute)},
		HasSession: true,
	}
	codexQuotaCache["conn-unknown-reset"] = CodexConnectionQuota{
		Session:    CodexQuotaWindow{RemainingPercentage: 0},
		HasSession: true,
	}
	codexQuotaMu.Unlock()

	if IsCodexConnectionExhausted("conn-old") {
		t.Error("an expired reset must not block")
	}
	// Without a reset we cannot know how long to skip the account, and an
	// unbounded block would take it out of service permanently.
	if IsCodexConnectionExhausted("conn-unknown-reset") {
		t.Error("a zero remaining with no reset must not block")
	}
}

// A fresh wham reading that still reports the limit reached must not resurrect
// an account a 429 already proved exhausted — the block is re-asserted until
// its reset passes.
func TestRefreshCodexQuota_ReassertsBlockOnOptimisticRefresh(t *testing.T) {
	ClearCodexQuotaCache()
	t.Cleanup(ClearCodexQuotaCache)

	srv := withCodexUsageServer(t, `{"rate_limit":{"limit_reached":true,"primary_window":{"used_percent":10},"secondary_window":{"used_percent":20}}}`)
	reset := time.Now().UTC().Add(time.Hour)
	BlockCodexConnectionUntil("conn-block", reset)

	if _, err := RefreshCodexQuota(t.Context(), srv.Client(), "conn-block", "tok"); err != nil {
		t.Fatalf("RefreshCodexQuota() error = %v", err)
	}
	if !IsCodexConnectionExhausted("conn-block") {
		t.Error("a refresh that still reports limit reached must not clear a live block")
	}
	if got := codexWindowReset(t, "conn-block", false); !got.Equal(reset) {
		t.Errorf("session reset = %v, want the 429 reset %v", got, reset)
	}
}

// The re-assert follows the width that was blocked, not the one it read. The
// 429 path parks the session width, so a cache entry already holding a parked
// session must keep it over a fresh reading that only flipped the flag.
func TestRefreshCodexQuota_ReassertFollowsBlockedWidth(t *testing.T) {
	ClearCodexQuotaCache()
	t.Cleanup(ClearCodexQuotaCache)

	srv := withCodexUsageServer(t, `{"rate_limit":{"primary_window":{"used_percent":10},"secondary_window":{"used_percent":20}}}`)
	reset := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	BlockCodexConnectionUntil("conn-weekly", reset)
	codexQuotaMu.Lock()
	q := codexQuotaCache["conn-weekly"]
	q.Weekly = CodexQuotaWindow{RemainingPercentage: 0, ResetAt: reset.Add(48 * time.Hour)}
	q.HasWeekly = true
	codexQuotaCache["conn-weekly"] = q
	codexQuotaMu.Unlock()

	if _, err := RefreshCodexQuota(t.Context(), srv.Client(), "conn-weekly", "tok"); err != nil {
		t.Fatalf("RefreshCodexQuota() error = %v", err)
	}
	if !IsCodexConnectionExhausted("conn-weekly") {
		t.Fatal("an optimistic refresh must keep a parked account parked")
	}
	if got := codexWindowReset(t, "conn-weekly", false); !got.Equal(reset) {
		t.Errorf("session reset = %v, want the block's %v", got, reset)
	}
	// The weekly width was never the one proved closed, so it takes the reading.
	if got := codexWindowReset(t, "conn-weekly", true); !got.IsZero() {
		t.Errorf("weekly reset = %v, want the fresh reading's zero", got)
	}
}

func codexWindowReset(t *testing.T, connectionID string, weekly bool) time.Time {
	t.Helper()
	codexQuotaMu.RLock()
	defer codexQuotaMu.RUnlock()
	if weekly {
		return codexQuotaCache[connectionID].Weekly.ResetAt
	}
	return codexQuotaCache[connectionID].Session.ResetAt
}

func TestRefreshCodexQuota_CachesExhaustedWindow(t *testing.T) {
	ClearCodexQuotaCache()
	t.Cleanup(ClearCodexQuotaCache)

	reset := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	srv := withCodexUsageServer(t, codexExhaustedPayload(reset))

	q, err := RefreshCodexQuota(t.Context(), srv.Client(), "conn-dead", "tok")
	if err != nil {
		t.Fatalf("RefreshCodexQuota() error = %v", err)
	}
	if !q.HasSession || !q.HasWeekly {
		t.Errorf("expected both windows cached, got %+v", q)
	}
	if q.Session.RemainingPercentage != 0 {
		t.Errorf("session remaining = %v, want 0", q.Session.RemainingPercentage)
	}
	if !IsCodexConnectionExhausted("conn-dead") {
		t.Error("expected the exhausted account to be blocked")
	}
}

func TestRefreshCodexQuota_ThrottlesRepeatCalls(t *testing.T) {
	ClearCodexQuotaCache()
	t.Cleanup(ClearCodexQuotaCache)

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"rate_limit":{"limit_reached":true,"primary_window":{"used_percent":5}}}`))
	}))
	t.Cleanup(srv.Close)
	withCodexUsageURL(t, srv.URL)

	for range 5 {
		if _, err := RefreshCodexQuota(t.Context(), srv.Client(), "conn-throttle", "tok"); err != nil {
			t.Fatalf("RefreshCodexQuota() error = %v", err)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("wham calls = %d, want 1 (30s throttle)", got)
	}
}

func TestRefreshCodexQuota_FailOpenPreservesLastReading(t *testing.T) {
	ClearCodexQuotaCache()
	t.Cleanup(ClearCodexQuotaCache)

	reset := time.Now().UTC().Add(2 * time.Hour)
	srv := withCodexUsageServer(t, codexExhaustedPayload(reset))
	if _, err := RefreshCodexQuota(t.Context(), srv.Client(), "conn-failopen", "tok"); err != nil {
		t.Fatalf("RefreshCodexQuota() error = %v", err)
	}
	if !IsCodexConnectionExhausted("conn-failopen") {
		t.Fatal("expected the account to be blocked after a successful read")
	}

	// Point wham at a dead endpoint and force a refresh past the throttle.
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(failing.Close)
	withCodexUsageURL(t, failing.URL)
	expireCodexRefresh(t, "conn-failopen")

	if _, err := RefreshCodexQuota(t.Context(), failing.Client(), "conn-failopen", "tok"); err == nil {
		t.Error("expected an error from a failing wham endpoint")
	}
	if !IsCodexConnectionExhausted("conn-failopen") {
		t.Error("a failed refresh must preserve the last known reading, not clear the block")
	}
}

func TestRefreshCodexQuota_CoalescesConcurrentCalls(t *testing.T) {
	ClearCodexQuotaCache()
	t.Cleanup(ClearCodexQuotaCache)

	var calls atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		<-release
		_, _ = w.Write([]byte(`{"rate_limit":{"primary_window":{"used_percent":5}}}`))
	}))
	t.Cleanup(srv.Close)
	withCodexUsageURL(t, srv.URL)

	const callers = 6
	done := make(chan struct{}, callers)
	for range callers {
		go func() {
			defer func() { done <- struct{}{} }()
			if _, err := RefreshCodexQuota(context.Background(), srv.Client(), "conn-coalesce", "tok"); err != nil {
				t.Errorf("RefreshCodexQuota() error = %v", err)
			}
		}()
	}

	// Let the first caller reach the handler, then release it.
	time.Sleep(100 * time.Millisecond)
	close(release)
	for range callers {
		<-done
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("wham calls = %d, want 1 (in-flight coalescing)", got)
	}
}

func TestRefreshCodexQuota_RequiresInputs(t *testing.T) {
	ClearCodexQuotaCache()
	t.Cleanup(ClearCodexQuotaCache)

	if _, err := RefreshCodexQuota(t.Context(), nil, "", "tok"); err == nil {
		t.Error("expected an error without a connection id")
	}
	if _, err := RefreshCodexQuota(t.Context(), nil, "conn", ""); err == nil {
		t.Error("expected an error without a token")
	}
}

func TestClearCodexQuotaBlock_UnblocksOnSuccess(t *testing.T) {
	ClearCodexQuotaCache()
	t.Cleanup(ClearCodexQuotaCache)

	BlockCodexConnectionUntil("conn-ok", time.Now().UTC().Add(time.Hour))
	if !IsCodexConnectionExhausted("conn-ok") {
		t.Fatal("expected a block")
	}
	ClearCodexQuotaBlock("conn-ok")
	if IsCodexConnectionExhausted("conn-ok") {
		t.Error("a successful request must clear the cached block")
	}
}

// The picker filter is what turns the cache into quota-aware fallback; without
// it a cached block would never skip the account.
func TestCodexConnectionIsSkippedByQuotaCache(t *testing.T) {
	ClearCodexQuotaCache()
	t.Cleanup(ClearCodexQuotaCache)

	if quotaCacheBlocked("codex", "conn-1", "gpt-6-sol") {
		t.Fatal("precondition: a fresh codex connection must not be blocked")
	}
	BlockCodexConnectionUntil("conn-1", time.Now().UTC().Add(time.Hour))
	if !quotaCacheBlocked("codex", "conn-1", "gpt-6-sol") {
		t.Error("expected the codex pre-filter to skip an exhausted account")
	}
	// Provider isolation: an antigravity filter must not fire for codex.
	if quotaCacheBlocked("antigravity", "conn-1", "gpt-6-sol") {
		t.Error("the antigravity pre-filter must not apply to codex")
	}
}

func codexResetBody(t *testing.T, reset time.Time) []byte {
	t.Helper()
	return []byte(`{"error":{"type":"usage_limit_reached","resets_at":` +
		strconv.FormatInt(reset.Unix(), 10) + `}}`)
}

func codexExhaustedPayload(reset time.Time) string {
	return `{"rate_limit":{"primary_window":{"used_percent":100,"reset_at":` +
		strconv.FormatInt(reset.Unix(), 10) + `},"secondary_window":{"used_percent":100,"reset_at":` +
		strconv.FormatInt(reset.Unix(), 10) + `}}}`
}

func withCodexUsageServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	withCodexUsageURL(t, srv.URL)
	return srv
}

func withCodexUsageURL(t *testing.T, url string) {
	t.Helper()
	prev := codexquota.UsageURL
	codexquota.UsageURL = url
	t.Cleanup(func() { codexquota.UsageURL = prev })
}

// expireCodexRefresh ages the throttle stamp so the next call actually refetches.
func expireCodexRefresh(t *testing.T, connectionID string) {
	t.Helper()
	codexQuotaMu.Lock()
	defer codexQuotaMu.Unlock()
	codexLastRefreshAt[connectionID] = time.Now().UTC().Add(-2 * MinCodexQuotaRefreshInterval)
}

// An out-of-band reset — a reset credit consumed in the Codex app — surfaces
// only as wham reporting limit_reached false, so a fresh snapshot saying so
// must drop the block the 429 cached.
func TestRefreshCodexQuota_FreshUnlimitedSnapshotClearsBlock(t *testing.T) {
	// An optimistic window whose umbrella limit_reached flag was not set must
	// not release the block: only the explicit flag proves the reset.
	tests := []struct {
		name          string
		body          string
		wantExhausted bool
	}{
		{
			name:          "limit_reached false releases the block",
			body:          `{"rate_limit":{"limit_reached":false,"primary_window":{"used_percent":10},"secondary_window":{"used_percent":20}}}`,
			wantExhausted: false,
		},
		{
			name:          "optimistic percentages alone do not release it",
			body:          `{"rate_limit":{"primary_window":{"used_percent":10},"secondary_window":{"used_percent":20}}}`,
			wantExhausted: true,
		},
		{
			name:          "limit_reached true keeps it",
			body:          `{"rate_limit":{"limit_reached":true,"primary_window":{"used_percent":10}}}`,
			wantExhausted: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ClearCodexQuotaCache()
			t.Cleanup(ClearCodexQuotaCache)

			srv := withCodexUsageServer(t, tt.body)
			BlockCodexConnectionUntil("conn-unblock", time.Now().UTC().Add(time.Hour))
			// The block always follows an earlier read, so the throttle is warm.
			expireCodexRefresh(t, "conn-unblock")

			if _, err := RefreshCodexQuota(t.Context(), srv.Client(), "conn-unblock", "tok"); err != nil {
				t.Fatalf("RefreshCodexQuota() error = %v", err)
			}
			if got := IsCodexConnectionExhausted("conn-unblock"); got != tt.wantExhausted {
				t.Errorf("exhausted = %v, want %v", got, tt.wantExhausted)
			}
		})
	}
}

// A cache hit inside the throttle window replays a snapshot whose flag says the
// limit is lifted. It must not clear the block: only a fresh reading can.
func TestRefreshCodexQuota_CachedSnapshotDoesNotClearBlock(t *testing.T) {
	ClearCodexQuotaCache()
	t.Cleanup(ClearCodexQuotaCache)

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"rate_limit":{"limit_reached":false,"primary_window":{"used_percent":10}}}`))
	}))
	t.Cleanup(srv.Close)
	withCodexUsageURL(t, srv.URL)

	if _, err := RefreshCodexQuota(t.Context(), srv.Client(), "conn-cached", "tok"); err != nil {
		t.Fatalf("RefreshCodexQuota() error = %v", err)
	}
	// Park it after the healthy read, so the cached row carries limit_reached false.
	BlockCodexConnectionUntil("conn-cached", time.Now().UTC().Add(time.Hour))
	if !IsCodexConnectionExhausted("conn-cached") {
		t.Fatal("precondition: expected a block")
	}

	if _, err := RefreshCodexQuota(t.Context(), srv.Client(), "conn-cached", "tok"); err != nil {
		t.Fatalf("RefreshCodexQuota() error = %v", err)
	}
	if !IsCodexConnectionExhausted("conn-cached") {
		t.Error("a throttled cache hit must not clear the block")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("wham calls = %d, want 1 (the second call must be a cache hit)", got)
	}
}

func codexQuotaConn(id, token string) *models.ProviderConnection {
	data, _ := json.Marshal(map[string]string{"apiKey": token})
	return &models.ProviderConnection{ID: id, Provider: "codex", Data: string(data)}
}

// The picker's only refresh trigger used to be a fresh 429 on the parked row —
// which the filter exists to avoid spending. An all-parked list must be probed
// so an out-of-band reset releases the account before a request is wasted, and
// a probe that still reports limited (or fails) must leave the list parked.
func TestFilterCodexQuotaExhausted_ProbesAllParkedRows(t *testing.T) {
	tests := []struct {
		name          string
		body          string
		status        int
		wantExhausted bool
	}{
		{
			name:          "out-of-band reset releases the account",
			body:          `{"rate_limit":{"limit_reached":false,"primary_window":{"used_percent":5}}}`,
			status:        http.StatusOK,
			wantExhausted: false,
		},
		{
			name:          "still limited keeps the block",
			body:          codexExhaustedPayload(time.Now().UTC().Add(time.Hour)),
			status:        http.StatusOK,
			wantExhausted: true,
		},
		{
			name:          "probe failure preserves the block",
			body:          `{}`,
			status:        http.StatusInternalServerError,
			wantExhausted: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ClearCodexQuotaCache()
			t.Cleanup(ClearCodexQuotaCache)

			var probes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				probes.Add(1)
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			t.Cleanup(srv.Close)
			withCodexUsageURL(t, srv.URL)

			conns := []*models.ProviderConnection{codexQuotaConn("conn-parked", "tok")}
			BlockCodexConnectionUntil("conn-parked", time.Now().UTC().Add(time.Hour))

			// The all-parked fail-open keeps the input either way, so what the
			// probe released shows up in the block, not in the slice length.
			if got := filterCodexQuotaExhausted(t.Context(), "codex", conns); len(got) != len(conns) {
				t.Errorf("len(filter) = %d, want %d", len(got), len(conns))
			}
			if n := probes.Load(); n != 1 {
				t.Errorf("wham probes = %d, want 1", n)
			}
			if got := IsCodexConnectionExhausted("conn-parked"); got != tt.wantExhausted {
				t.Errorf("exhausted = %v, want %v", got, tt.wantExhausted)
			}
		})
	}
}

// Inside the refresh interval the probe must not re-hit wham on every pick.
func TestFilterCodexQuotaExhausted_ProbeThrottled(t *testing.T) {
	ClearCodexQuotaCache()
	t.Cleanup(ClearCodexQuotaCache)

	var probes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probes.Add(1)
		_, _ = w.Write([]byte(codexExhaustedPayload(time.Now().UTC().Add(time.Hour))))
	}))
	t.Cleanup(srv.Close)
	withCodexUsageURL(t, srv.URL)

	conns := []*models.ProviderConnection{codexQuotaConn("conn-throttled", "tok")}
	BlockCodexConnectionUntil("conn-throttled", time.Now().UTC().Add(time.Hour))

	for range 3 {
		filterCodexQuotaExhausted(t.Context(), "codex", conns)
	}
	if got := probes.Load(); got != 1 {
		t.Errorf("wham probes = %d, want 1 (30s throttle)", got)
	}
}
