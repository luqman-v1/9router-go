package tunnel

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"net/http"
	"time"

	"9router/proxy/internal/log"
)

// registerURL maps a shortId onto its current tunnel URL at the worker. It is
// best-effort: the tunnel works without it, only the stable public URL does
// not, so a failure here must not abort an otherwise healthy enable.
//
// Every failure is logged, because a silent one is indistinguishable from a
// slow one at the health check: the probe waits out its full budget against a
// publicUrl that was never mapped, and the console shows only the timeout.
func registerURL(shortID, tunnelURL string) bool {
	if shortID == "" || tunnelURL == "" {
		return false
	}
	body, err := json.Marshal(map[string]string{"shortId": shortID, "tunnelUrl": tunnelURL})
	if err != nil {
		log.Error("tunnel", "worker register: marshal failed", "shortId", shortID, "error", err)
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, workerBaseURL+"/api/tunnel/register", bytes.NewReader(body))
	if err != nil {
		log.Error("tunnel", "worker register: request build failed", "shortId", shortID, "error", err)
		return false
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := registerClient.Do(req)
	if err != nil {
		// This is the failure that costs the operator a minute: the publicUrl
		// is never mapped, so the health check polls it for its whole budget
		// and then reports a timeout with nothing pointing here.
		log.Error("tunnel", "worker register: request failed — publicUrl will not resolve",
			"shortId", shortID, "workerUrl", workerBaseURL, "error", err)
		return false
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		log.Error("tunnel", "worker register: non-2xx response — publicUrl will not resolve",
			"shortId", shortID, "workerUrl", workerBaseURL, "status", resp.Status)
		return false
	}
	log.Info("tunnel", "worker register: shortId mapped", "shortId", shortID, "tunnelUrl", tunnelURL)
	return true
}

var registerClient = &http.Client{
	Timeout:   12 * time.Second,
	Transport: newPublicDNSTransport(),
}
