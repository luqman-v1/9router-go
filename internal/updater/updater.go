package updater

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"sync"
	"time"

	"9router/proxy/internal/log"

	"github.com/samber/lo"
)

// CurrentVersion is the active 9router-go application version.
// Can be overridden at build time via -ldflags "-X 9router/proxy/internal/updater.CurrentVersion=1.8.8"
// Default fallback is read from version.json at init if not overridden.
var CurrentVersion = "1.9.23-exp.1"

// DefaultUpdateURL is the primary remote version manifest URL.
var DefaultUpdateURL = "https://raw.githubusercontent.com/luqman-v1/9router-go/main/version.json"

// DefaultGitHubRepo is the repository for GitHub Releases API fallback.
var DefaultGitHubRepo = "luqman-v1/9router-go"

// DefaultCheckInterval is the periodic background update check interval (6 hours).
const DefaultCheckInterval = 6 * time.Hour

var (
	cachedInfo        *UpdateInfo
	cacheMu           sync.RWMutex
	lastCheckTime     time.Time
	autoUpdateEnabled bool
	autoUpdateMu      sync.RWMutex
	updateInProgress  bool
	updateProgressMu  sync.Mutex
)

// UpdateInfo holds detailed version and asset information.
type UpdateInfo struct {
	CurrentVersion string `json:"currentVersion"`
	LatestVersion  string `json:"latestVersion"`
	HasUpdate      bool   `json:"hasUpdate"`
	DownloadURL    string `json:"downloadUrl"`
	ReleaseNotes   string `json:"releaseNotes"`
	GoVersion      string `json:"goVersion"`
	OS             string `json:"os"`
	Arch           string `json:"arch"`
	CheckedAt      string `json:"checkedAt"`
	SHA256         string `json:"sha256,omitempty"`
	Source         string `json:"source,omitempty"` // "manifest" or "github_releases"
}

// UpdaterStatus represents the live background auto-update engine status.
type UpdaterStatus struct {
	CurrentVersion    string      `json:"currentVersion"`
	LatestVersion     string      `json:"latestVersion"`
	HasUpdate         bool        `json:"hasUpdate"`
	AutoUpdateEnabled bool        `json:"autoUpdateEnabled"`
	UpdateInProgress  bool        `json:"updateInProgress"`
	LastCheckTime     string      `json:"lastCheckTime,omitempty"`
	CheckInterval     string      `json:"checkInterval"`
	CachedInfo        *UpdateInfo `json:"cachedInfo,omitempty"`
}

// SetAutoUpdate sets the auto-update flag in memory.
func SetAutoUpdate(enabled bool) {
	autoUpdateMu.Lock()
	defer autoUpdateMu.Unlock()
	autoUpdateEnabled = enabled
}

// IsAutoUpdateEnabled returns whether auto-update is currently active.
func IsAutoUpdateEnabled() bool {
	autoUpdateMu.RLock()
	defer autoUpdateMu.RUnlock()
	return autoUpdateEnabled
}

// GetCachedInfo returns the latest cached UpdateInfo or a default.
func GetCachedInfo() *UpdateInfo {
	cacheMu.RLock()
	defer cacheMu.RUnlock()

	if cachedInfo != nil {
		return cachedInfo
	}

	return &UpdateInfo{
		CurrentVersion: CurrentVersion,
		LatestVersion:  CurrentVersion,
		HasUpdate:      false,
		GoVersion:      runtime.Version(),
		OS:             runtime.GOOS,
		Arch:           runtime.GOARCH,
		CheckedAt:      time.Now().UTC().Format(time.RFC3339),
	}
}

// GetStatus returns the complete updater subsystem status.
func GetStatus() *UpdaterStatus {
	cacheMu.RLock()
	info := cachedInfo
	lastCheck := ""
	if !lastCheckTime.IsZero() {
		lastCheck = lastCheckTime.UTC().Format(time.RFC3339)
	}
	cacheMu.RUnlock()

	updateProgressMu.Lock()
	inProg := updateInProgress
	updateProgressMu.Unlock()

	latestVer := CurrentVersion
	hasUp := false
	if info != nil {
		latestVer = info.LatestVersion
		hasUp = info.HasUpdate
	}

	return &UpdaterStatus{
		CurrentVersion:    CurrentVersion,
		LatestVersion:     latestVer,
		HasUpdate:         hasUp,
		AutoUpdateEnabled: IsAutoUpdateEnabled(),
		UpdateInProgress:  inProg,
		LastCheckTime:     lastCheck,
		CheckInterval:     DefaultCheckInterval.String(),
		CachedInfo:        info,
	}
}

// githubReleasesAPI is the GitHub Releases endpoint template, overridden by the
// UPSTREAM_API_BASE release pipeline. It stays a template with a single verb so
// a test can point the fallback at a local server.
var githubReleasesAPI = lo.CoalesceOrEmpty(os.Getenv("UPSTREAM_API_BASE"), "https://api.github.com") + "/repos/%s/releases/latest"

// CheckUpdate queries remote version sources (manifest or GitHub Releases API) and compares semver.
//
// The manifest is tried first, but it is only allowed to answer when it can
// actually produce an installable update. Since #72 made the digest mandatory,
// a manifest that carries no sha256 is a dead end: PerformSelfUpdate refuses
// every install that reaches it, and the fallback that CAN fill the digest from
// the release's SHA256SUMS.txt would never run. version.json ships only
// latestVersion and releaseNotes — no downloadUrl, since a single URL cannot
// name a per-platform asset and pre-1.9.22 clients install it verbatim — so
// taking it on trust made the checksum path unreachable in production and
// broke `9router-go update` outright. A manifest without a digest therefore
// falls through to the GitHub Releases API, and its version metadata is used
// only if that fails too.
//
// The version a manifest advertises is a pin, not a hint (opt85): when the
// feed answers a DIFFERENT version, the manual update still installs the
// manifest's. The feed fills only what the pin lacks — the digest, and only
// for that same version, since another version's digest verifies a different
// binary. The same-version fill also takes the feed's asset URL, because the
// digest is verified against the bytes at that URL and a manifest's own URL
// may name the release page, whose HTML hashes to nothing like the asset
// (#3153).
func CheckUpdate(ctx context.Context) (*UpdateInfo, error) {
	updateURL := lo.CoalesceOrEmpty(os.Getenv("UPDATE_URL"), DefaultUpdateURL)
	repo := lo.CoalesceOrEmpty(os.Getenv("UPDATE_REPO"), DefaultGitHubRepo)
	// An unconfigured channel is a fork that links both defaults empty, not a
	// reason to dial someone else's release API. Refusing here keeps a build
	// with no channel from silently reaching upstream's manifest or repo.
	//
	// It has to be both: a build that configures only one of the two sources
	// has a channel, and refusing it would turn a working manifest-only (or
	// repo-only) fork off entirely. Each source below is skipped when its own
	// setting is empty instead.
	if updateURL == "" && repo == "" {
		return nil, fmt.Errorf("update channel is not configured")
	}

	// 1. Try manifest URL first
	var info *UpdateInfo
	var manifestErr error
	if updateURL != "" {
		info, manifestErr = checkManifest(ctx, updateURL)
	} else {
		manifestErr = fmt.Errorf("no manifest channel configured")
	}
	if manifestErr == nil && info != nil {
		if info.SHA256 != "" || !info.HasUpdate {
			cacheUpdateInfo(info)
			return info, nil
		}
		// A manifest that advertises an update it cannot describe with a digest
		// is not an answer, only a lead. Keep it as the fallback so an outage
		// in the Releases API still shows the notes.
		log.Debug("updater", "manifest has no sha256, trying github releases", "url", updateURL)
	}

	// 2. Fallback to GitHub Releases API
	var ghInfo *UpdateInfo
	var ghErr error
	if repo != "" {
		ghURL := fmt.Sprintf(githubReleasesAPI, repo)
		log.Debug("updater", "checking github releases fallback", "repo", repo)
		ghInfo, ghErr = checkGitHubReleases(ctx, ghURL)
	} else {
		ghErr = fmt.Errorf("no repo channel configured")
	}
	if ghErr == nil && ghInfo != nil {
		// opt85: a manifest that advertised a version is the pin — the
		// manual update installs THAT version, never whatever the feed
		// happens to consider latest. The feed may only fill what the
		// pin lacks, and only when it describes the same version:
		// another version's digest verifies a different binary, so
		// borrowing it would make the install unverifiable rather
		// than pin it.
		if info != nil && info.HasUpdate {
			if ghInfo.LatestVersion == info.LatestVersion {
				info.SHA256 = ghInfo.SHA256
				// The digest verifies the bytes at DownloadURL, so the fill
				// takes the feed's platform asset URL too: version.json
				// names the release page (`…/releases/latest`), whose HTML
				// can never hash to the asset digest (#3153).
				info.DownloadURL = ghInfo.DownloadURL
			}
			log.Debug("updater", "manifest pin wins over release feed", "pinned", info.LatestVersion, "feed", ghInfo.LatestVersion)
			cacheUpdateInfo(info)
			return info, nil
		}
		cacheUpdateInfo(ghInfo)
		return ghInfo, nil
	}
	if info != nil {
		cacheUpdateInfo(info)
		return info, nil
	}

	if manifestErr != nil {
		return nil, fmt.Errorf("check update failed: manifest error (%w), github releases error (%w)", manifestErr, ghErr)
	}
	return nil, ghErr
}

func cacheUpdateInfo(info *UpdateInfo) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	cachedInfo = info
	lastCheckTime = time.Now()
}

// StartBackgroundCheck initiates recurring background update check and executes auto-update when enabled.
func StartBackgroundCheck(ctx context.Context, initialAutoUpdate bool) {
	SetAutoUpdate(initialAutoUpdate)

	// Check custom interval from env
	interval := DefaultCheckInterval
	if envHours := os.Getenv("AUTO_UPDATE_INTERVAL_HOURS"); envHours != "" {
		if h, err := strconv.Atoi(envHours); err == nil && h > 0 {
			interval = time.Duration(h) * time.Hour
		}
	}

	go func() {
		// Initial startup check after 5 seconds
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}

		runCheckCycle(ctx)

		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runCheckCycle(ctx)
			}
		}
	}()
}

func runCheckCycle(ctx context.Context) {
	checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	info, err := CheckUpdate(checkCtx)
	if err != nil {
		log.Debug("updater", "periodic update check failed", "error", err)
		return
	}

	if !info.HasUpdate {
		log.Debug("updater", "9router-go is up to date", "version", info.CurrentVersion)
		return
	}

	log.Info("updater", "NEW 9ROUTER-GO VERSION AVAILABLE!",
		"current", info.CurrentVersion,
		"latest", info.LatestVersion,
		"downloadUrl", info.DownloadURL,
	)

	// An unattended install must not move a user on a final release onto a
	// prerelease of the next one. The CLI and the dashboard trigger keep
	// working, so an RC is still one command away.
	if !autoApplyAllowed(info.CurrentVersion, info.LatestVersion) {
		log.Info("updater", "auto-update skipped: prerelease does not replace a final release — install it manually",
			"current", info.CurrentVersion, "latest", info.LatestVersion)
		return
	}

	if IsAutoUpdateEnabled() || os.Getenv("AUTO_UPDATE") == "true" {
		log.Info("updater", "auto-update is enabled — applying update...", "version", info.LatestVersion)
		if err := PerformSelfUpdate(info.DownloadURL, info.SHA256); err != nil {
			log.Error("updater", "auto-update download/apply failed", "error", err)
		} else {
			log.Info("updater", "auto-update applied successfully! Restarting process...")
			restartSelf()
		}
	}
}

// CompareVersions compares two semver strings (v1 > v2 -> 1, v1 < v2 -> -1, v1 == v2 -> 0).
func CompareVersions(v1, v2 string) int {
	return compareSemver(parseSemver(v1), parseSemver(v2))
}

func autoApplyAllowed(current, latest string) bool {
	return parseSemver(current).hasPrerelease() || !parseSemver(latest).hasPrerelease()
}
