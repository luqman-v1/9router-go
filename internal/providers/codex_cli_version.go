package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Live @openai/codex version for the codex_cli_rs/x.y.z identity, resolved from
// npm like chat.ClaudeCLIVersion. It is never applied below the bundled
// CodexCLIVersion, and a failed lookup keeps the last known value.
const (
	codexCLINPMURL     = "https://registry.npmjs.org/@openai/codex/latest"
	codexCLIVersionTTL = 6 * time.Hour
	codexCLIRetry      = 10 * time.Minute
	codexCLILookupTO   = 3 * time.Second
)

var (
	semverRE = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

	codexLiveMu      sync.RWMutex
	codexLiveVersion string
	codexNextCheck   time.Time
	// codexNPMURL is a var so tests can aim it at an httptest server.
	codexNPMURL = codexCLINPMURL
)

// semverNewer reports whether a > b for plain x.y.z triples; invalid input is never newer.
func semverNewer(a, b string) bool {
	if !semverRE.MatchString(a) || !semverRE.MatchString(b) {
		return false
	}
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := range 3 {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x > y
		}
	}
	return false
}

// LiveCodexCLIVersion is the newer of the npm-resolved version and CodexCLIVersion.
func LiveCodexCLIVersion() string {
	codexLiveMu.RLock()
	defer codexLiveMu.RUnlock()
	if semverNewer(codexLiveVersion, CodexCLIVersion) {
		return codexLiveVersion
	}
	return CodexCLIVersion
}

// RefreshCodexCLIVersion looks the version up when the cached answer is stale.
// Cheap to call often: it returns at once while the cache is fresh.
func RefreshCodexCLIVersion(ctx context.Context) error {
	codexLiveMu.Lock()
	defer codexLiveMu.Unlock() // serialises concurrent lookups; the 3s timeout bounds the hold
	if time.Now().Before(codexNextCheck) {
		return nil
	}
	v, err := fetchCodexNPMVersion(ctx)
	if err != nil {
		codexNextCheck = time.Now().Add(codexCLIRetry)
		return fmt.Errorf("codex npm version: %w", err)
	}
	codexLiveVersion = v
	codexNextCheck = time.Now().Add(codexCLIVersionTTL)
	return nil
}

func fetchCodexNPMVersion(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, codexCLILookupTO)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, codexNPMURL, nil)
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

// CodexIdentityHeaders returns the live User-Agent and version header values.
func CodexIdentityHeaders() (userAgent, version string) {
	v := LiveCodexCLIVersion()
	return "codex_cli_rs/" + v, v
}
