package providers

import (
	"context"
	"fmt"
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
	v, err := fetchNPMVersion(ctx, codexNPMURL, codexCLILookupTO)
	if err != nil {
		codexNextCheck = time.Now().Add(codexCLIRetry)
		return fmt.Errorf("codex npm version: %w", err)
	}
	codexLiveVersion = v
	codexNextCheck = time.Now().Add(codexCLIVersionTTL)
	return nil
}

// CodexIdentityHeaders returns the live User-Agent and version header values.
func CodexIdentityHeaders() (userAgent, version string) {
	v := LiveCodexCLIVersion()
	return "codex_cli_rs/" + v, v
}
