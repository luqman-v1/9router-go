package dashboard

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sync"
	"time"

	"9router/proxy/internal/handlerutil"
)

const proxyPoolHealthConcurrency = 4

type proxyPoolHealthResult struct {
	PoolID  string `json:"poolId"`
	Name    string `json:"name"`
	Success bool   `json:"success"`
	Status  string `json:"status"`
	Latency int64  `json:"latency"`
	Error   string `json:"error,omitempty"`
}

type proxyPoolHealthJob struct {
	mu         sync.Mutex
	running    bool
	total      int
	done       int
	passed     int
	failed     int
	results    []proxyPoolHealthResult
	startedAt  time.Time
	finishedAt time.Time
}

var proxyPoolHealth = &proxyPoolHealthJob{}

func resetProxyPoolHealthJobForTest() {
	proxyPoolHealth.mu.Lock()
	defer proxyPoolHealth.mu.Unlock()
	proxyPoolHealth.running = false
	proxyPoolHealth.total = 0
	proxyPoolHealth.done = 0
	proxyPoolHealth.passed = 0
	proxyPoolHealth.failed = 0
	proxyPoolHealth.results = nil
	proxyPoolHealth.startedAt = time.Time{}
	proxyPoolHealth.finishedAt = time.Time{}
}

func (j *proxyPoolHealthJob) snapshot() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	results := j.results
	if results == nil {
		results = []proxyPoolHealthResult{}
	}
	body := map[string]any{
		"running":   j.running,
		"total":     j.total,
		"completed": j.done,
		"passed":    j.passed,
		"failed":    j.failed,
		"results":   results,
	}
	if !j.startedAt.IsZero() {
		body["startedAt"] = j.startedAt.UTC().Format(time.RFC3339)
	}
	if !j.finishedAt.IsZero() {
		body["finishedAt"] = j.finishedAt.UTC().Format(time.RFC3339)
	}
	return body
}

func (j *proxyPoolHealthJob) start(total int) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.running {
		return false
	}
	j.running = true
	j.total = total
	j.done = 0
	j.passed = 0
	j.failed = 0
	j.results = nil
	j.startedAt = time.Now().UTC()
	j.finishedAt = time.Time{}
	return true
}

func (j *proxyPoolHealthJob) record(r proxyPoolHealthResult) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.done++
	if r.Success {
		j.passed++
	} else {
		j.failed++
	}
	j.results = append(j.results, r)
}

func (j *proxyPoolHealthJob) finish() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.running = false
	j.finishedAt = time.Now().UTC()
}

type proxyPoolHealthTarget struct {
	id   string
	name string
}

func (h *DashboardHandler) HandleTestAllProxyPools(w http.ResponseWriter, r *http.Request) {
	pools, err := h.Repo.ListProxyPools()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	targets := make([]proxyPoolHealthTarget, 0, len(pools))
	for _, p := range pools {
		id, _ := p["id"].(string)
		if id == "" {
			continue
		}
		name, _ := p["name"].(string)
		targets = append(targets, proxyPoolHealthTarget{id: id, name: name})
	}

	if !proxyPoolHealth.start(len(targets)) {
		// 409 carries the running snapshot: the operator's second click
		// must see the progress, not a dead "already running".
		handlerutil.WriteJSON(w, http.StatusConflict, proxyPoolHealth.snapshot())
		return
	}

	go h.runProxyPoolHealthChecks(targets)
	handlerutil.WriteJSON(w, http.StatusAccepted, proxyPoolHealth.snapshot())
}

func (h *DashboardHandler) HandleGetProxyPoolHealthJob(w http.ResponseWriter, r *http.Request) {
	handlerutil.WriteJSON(w, http.StatusOK, proxyPoolHealth.snapshot())
}

func (h *DashboardHandler) runProxyPoolHealthChecks(targets []proxyPoolHealthTarget) {
	defer proxyPoolHealth.finish()
	ctx := context.Background()
	sem := make(chan struct{}, proxyPoolHealthConcurrency)
	var wg sync.WaitGroup
	for _, t := range targets {
		wg.Add(1)
		go func(t proxyPoolHealthTarget) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			ok, latencyMs, errStr := h.probeProxyPoolOutcome(ctx, t.id)
			h.persistProxyPoolHealth(t.id, ok, latencyMs, errStr)
			status := "passed"
			if !ok {
				status = "failed"
			}
			proxyPoolHealth.record(proxyPoolHealthResult{
				PoolID:  t.id,
				Name:    t.name,
				Success: ok,
				Status:  status,
				Latency: latencyMs,
				Error:   errStr,
			})
		}(t)
	}
	wg.Wait()
}

func (h *DashboardHandler) probeProxyPoolOutcome(ctx context.Context, id string) (ok bool, latencyMs int64, errStr string) {
	pool, err := h.Repo.GetProxyPool(id)
	if err != nil || pool == nil {
		return false, 0, "proxy pool not found"
	}

	targetURL := pool.NextURL()
	if targetURL == "" {
		return false, 0, "no proxy URLs configured"
	}

	// Upstream parity: relay-type pools (vercel/cloudflare/deno) are not HTTP
	// proxies but plain HTTPS endpoints that forward based on x-relay-*
	// headers. Dialing them via http.ProxyURL breaks with
	// "malformed HTTP status code", so they get the upstream relay test.
	if pool.IsEdgeRelay() {
		return h.probeRelayPool(ctx, targetURL)
	}

	tr, probeErr := poolProbeTransport(targetURL)
	if probeErr != "" {
		return false, 0, probeErr
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Transport: tr,
		Timeout:   5 * time.Second,
	}

	// Dual probe: some networks block Google, which would report a working
	// proxy as dead. Fall back to a Cloudflare endpoint before giving up. The
	// reported latency always belongs to the attempt that decided the
	// outcome, so a slow primary failure never inflates a fast fallback.
	ok, latencyMs, primaryErr := probeViaProxy(ctx, client, h.primaryProbeURL())
	if ok {
		return true, latencyMs, ""
	}

	ok, latencyMs, secondaryErr := probeViaProxy(ctx, client, h.secondaryProbeURL())
	if ok {
		return true, latencyMs, ""
	}

	return false, 0, probeFailureMessage(primaryErr, secondaryErr)
}

// probeRelayPool tests a deploy-relay pool (vercel/cloudflare/deno) the way
// upstream does: a plain GET to the relay URL with x-relay-target and
// x-relay-path headers (mirrors testVercelRelay in the Next.js dashboard).
// A relay answers HTTP requests, not CONNECT tunnels, so dialing it through
// http.ProxyURL fails with "malformed HTTP status code".
func (h *DashboardHandler) probeRelayPool(ctx context.Context, relayURL string) (ok bool, latencyMs int64, errStr string) {
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, relayURL, nil)
	if err != nil {
		return false, 0, "invalid relay URL format"
	}
	req.Header.Set("x-relay-target", "https://httpbin.org")
	req.Header.Set("x-relay-path", "/get")
	tr := &http.Transport{
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Transport: tr,
		Timeout:   10 * time.Second,
	}
	resp, err := client.Do(req)
	if err != nil {
		msg := err.Error()
		var urlErr *url.Error
		if errors.As(err, &urlErr) && urlErr.Timeout() {
			msg = "Relay test timed out"
		}
		return false, 0, msg
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return false, 0, "relay test failed with status " + resp.Status
	}
	return true, time.Since(start).Milliseconds(), ""
}

func statusOf(ok bool) string {
	if ok {
		return "passed"
	}
	return "failed"
}

func (h *DashboardHandler) persistProxyPoolHealth(id string, ok bool, latencyMs int64, errStr string) {
	updates := map[string]any{
		"testStatus":   statusOf(ok),
		"lastTestedAt": time.Now().UTC().Format(time.RFC3339),
	}
	if !ok {
		latencyMs = 0
		if errStr == "" {
			errStr = "connection timed out or failed"
		}
		// A dead pool drops out of rotation: a failed check is the signal
		// the request path would otherwise have to learn the hard way.
		updates["isActive"] = false
	}
	updates["lastError"] = errStr
	updates["latency"] = latencyMs
	_ = h.Repo.UpdateProxyPool(id, updates)
}
