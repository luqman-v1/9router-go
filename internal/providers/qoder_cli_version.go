package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// Live @qoder-ai/qodercli version for Cosy-Version and the qodercli/ UA.
// qodercli 1.2.1 reads its own compiled version ("1.2.1") into both headers;
// the registry lookup follows npm's latest so the gateway does not drift onto
// a version Qoder treats as stale. A failed lookup keeps the last good value.
const (
	qoderCLINPMURL         = "https://registry.npmjs.org/@qoder-ai/qodercli/latest"
	qoderCLIVersionTTL     = 6 * time.Hour
	qoderCLIRetry          = 10 * time.Minute
	qoderCLILookupTO       = 3 * time.Second
	QoderCLIVersionDefault = "1.2.1"
)

var (
	qoderLiveMu      sync.RWMutex
	qoderLiveVersion string
	qoderNextCheck   time.Time
	// qoderNPMURL is a var so tests can aim it at an httptest server.
	qoderNPMURL = qoderCLINPMURL
)

// QoderCLIVersion is the newer of the npm-resolved version and the bundled
// 1.2.1. QODER_CLI_VERSION pins it (operator escape hatch, read live).
func QoderCLIVersion() string {
	if pin := strings.TrimSpace(os.Getenv("QODER_CLI_VERSION")); semverRE.MatchString(pin) {
		return pin
	}
	qoderLiveMu.RLock()
	live := qoderLiveVersion
	qoderLiveMu.RUnlock()
	if semverNewer(live, QoderCLIVersionDefault) {
		return live
	}
	return QoderCLIVersionDefault
}

// QoderUserAgent returns the qodercli/<version> User-Agent.
func QoderUserAgent() string {
	return "qodercli/" + QoderCLIVersion()
}

// RefreshQoderCLIVersion looks the version up when the cached answer is stale.
func RefreshQoderCLIVersion(ctx context.Context) error {
	qoderLiveMu.Lock()
	defer qoderLiveMu.Unlock() // serialises lookups; the 3s timeout bounds the hold
	if time.Now().Before(qoderNextCheck) {
		return nil
	}
	v, err := fetchNPMVersion(ctx, qoderNPMURL, qoderCLILookupTO)
	if err != nil {
		qoderNextCheck = time.Now().Add(qoderCLIRetry)
		return fmt.Errorf("qoder npm version: %w", err)
	}
	qoderLiveVersion = v
	qoderNextCheck = time.Now().Add(qoderCLIVersionTTL)
	return nil
}

// fetchNPMVersion reads the version from a registry latest document.
func fetchNPMVersion(ctx context.Context, url string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("npm status %d", resp.StatusCode)
	}
	var body struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", err
	}
	if !semverRE.MatchString(body.Version) {
		return "", fmt.Errorf("invalid version %q", body.Version)
	}
	return body.Version, nil
}
