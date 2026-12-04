package dashboard

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/proxy"
)

// HandleProxyTest handles POST /api/settings/proxy-test: HEAD a test URL
// through the candidate proxy and report reachability + latency.
func (h *DashboardHandler) HandleProxyTest(w http.ResponseWriter, r *http.Request) {
	reqBytes, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writePlainError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	var body struct {
		ProxyURL  string `json:"proxyUrl"`
		TestURL   string `json:"testUrl"`
		TimeoutMS int    `json:"timeoutMs"`
	}
	if err := json.Unmarshal(reqBytes, &body); err != nil {
		writePlainError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	proxyURL := strings.TrimSpace(body.ProxyURL)
	if proxyURL == "" {
		handlerutil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "proxyUrl is required"})
		return
	}
	parsed, err := url.Parse(proxyURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		handlerutil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Invalid proxy URL: " + proxyURL})
		return
	}

	testURL := strings.TrimSpace(body.TestURL)
	if testURL == "" {
		testURL = proxyDefaultURL
	}
	parsedTest, err := url.Parse(testURL)
	if err != nil || (parsedTest.Scheme != "http" && parsedTest.Scheme != "https") || parsedTest.Host == "" {
		handlerutil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Invalid test URL: " + testURL})
		return
	}
	timeout := proxyTimeout
	if body.TimeoutMS > 0 {
		timeout = time.Duration(body.TimeoutMS) * time.Millisecond
		if timeout > proxyMaxTimeout {
			timeout = proxyMaxTimeout
		}
	}

	tr := proxy.NewSafeTransportForProxy(parsed.String())
	client := &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}
	started := time.Now()
	req, err := http.NewRequestWithContext(r.Context(), http.MethodHead, testURL, nil)
	if err != nil {
		handlerutil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	req.Header.Set("User-Agent", "9Router")

	resp, err := client.Do(req)
	if err != nil {
		handlerutil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))

	elapsedMs := time.Since(started).Milliseconds()
	ok := resp.StatusCode >= 200 && resp.StatusCode < 300
	if !ok {
		// Next reports the upstream status back so the UI can show it.
		handlerutil.WriteJSON(w, resp.StatusCode, map[string]any{"ok": false, "error": "Proxy test failed"})
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"status":     resp.StatusCode,
		"statusText": strings.TrimPrefix(resp.Status, " "),
		"url":        testURL,
		"elapsedMs":  elapsedMs,
	})
}
