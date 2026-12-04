package updater

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"time"
)

func checkManifest(ctx context.Context, url string) (*UpdateInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("manifest HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}

	var remote struct {
		Version       string            `json:"version"`
		LatestVersion string            `json:"latestVersion"`
		DownloadURL   string            `json:"downloadUrl"`
		DownloadURLs  map[string]string `json:"downloadUrls"`
		ReleaseNotes  string            `json:"releaseNotes"`
		SHA256        string            `json:"sha256"`
	}
	if err := json.Unmarshal(body, &remote); err != nil {
		return nil, err
	}

	versionStr := remote.LatestVersion
	if versionStr == "" {
		versionStr = remote.Version
	}
	if versionStr == "" {
		return nil, fmt.Errorf("manifest missing version field")
	}

	latestVersion := strings.TrimPrefix(versionStr, "v")
	current := strings.TrimPrefix(CurrentVersion, "v")
	hasUpdate := CompareVersions(latestVersion, current) > 0

	platformKey := fmt.Sprintf("%s_%s", runtime.GOOS, runtime.GOARCH)
	downloadURL := ""
	if remote.DownloadURLs != nil {
		downloadURL = remote.DownloadURLs[platformKey]
		if downloadURL == "" {
			downloadURL = remote.DownloadURLs["default"]
		}
	}
	if downloadURL == "" {
		downloadURL = remote.DownloadURL
	}

	return &UpdateInfo{
		CurrentVersion: CurrentVersion,
		LatestVersion:  latestVersion,
		HasUpdate:      hasUpdate,
		DownloadURL:    downloadURL,
		ReleaseNotes:   remote.ReleaseNotes,
		GoVersion:      runtime.Version(),
		OS:             runtime.GOOS,
		Arch:           runtime.GOARCH,
		CheckedAt:      time.Now().UTC().Format(time.RFC3339),
		SHA256:         remote.SHA256,
		Source:         "manifest",
	}, nil
}

func checkGitHubReleases(ctx context.Context, apiURL string) (*UpdateInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	req.Header.Set("User-Agent", "9router-go/"+CurrentVersion)

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github releases HTTP %d", resp.StatusCode)
	}

	var release struct {
		TagName string         `json:"tag_name"`
		Name    string         `json:"name"`
		Body    string         `json:"body"`
		Assets  []releaseAsset `json:"assets"`
	}

	if err := json.UnmarshalRead(resp.Body, &release); err != nil {
		return nil, err
	}

	latestVersion := strings.TrimPrefix(release.TagName, "v")
	current := strings.TrimPrefix(CurrentVersion, "v")
	hasUpdate := CompareVersions(latestVersion, current) > 0

	downloadURL := matchReleaseAsset(release.Assets, runtime.GOOS, runtime.GOARCH)

	// A missing digest only disables the install: PerformSelfUpdate refuses to
	// rename over the running binary without one, and the user can still see
	// the release notes and update manually.
	sha256 := ""
	if digest, err := lookupAssetSHA256(ctx, release.Assets, downloadURL); err != nil {
		logChecksumLookupFailure(latestVersion, err)
	} else {
		sha256 = digest
	}

	return &UpdateInfo{
		CurrentVersion: CurrentVersion,
		LatestVersion:  latestVersion,
		HasUpdate:      hasUpdate,
		DownloadURL:    downloadURL,
		ReleaseNotes:   release.Body,
		GoVersion:      runtime.Version(),
		OS:             runtime.GOOS,
		Arch:           runtime.GOARCH,
		SHA256:         sha256,
		CheckedAt:      time.Now().UTC().Format(time.RFC3339),
		Source:         "github_releases",
	}, nil
}

func archAliases(archKey string) []string {
	archKey = strings.ToLower(archKey)
	switch archKey {
	case "amd64", "x86_64", "x64":
		return []string{"amd64", "x86_64", "x64"}
	case "arm64", "aarch64":
		return []string{"arm64", "aarch64"}
	case "386", "x86", "i386":
		return []string{"386", "x86", "i386"}
	default:
		return []string{archKey}
	}
}

// matchReleaseAsset finds the best matching asset URL for target OS and Architecture.
func matchReleaseAsset(assets []releaseAsset, targetOS, targetArch string) string {
	osKey := strings.ToLower(targetOS)
	archNames := archAliases(targetArch)

	for _, asset := range assets {
		name := strings.ToLower(asset.Name)
		// The tray companion (9router-go-tray-…) carries the same OS and
		// arch substrings as the server binary; it must never be picked
		// as the self-update payload (#1229).
		if strings.Contains(name, "tray") {
			continue
		}
		// Check OS match
		if !strings.Contains(name, osKey) {
			continue
		}
		// Check Arch match
		for _, arch := range archNames {
			if strings.Contains(name, arch) {
				return asset.BrowserDownloadURL
			}
		}
	}

	// Fallback to first non-checksum asset
	for _, asset := range assets {
		name := strings.ToLower(asset.Name)
		if strings.Contains(name, "tray") {
			continue
		}
		if !strings.HasSuffix(name, ".sha256") && !strings.HasSuffix(name, ".md5") && !strings.HasSuffix(name, ".txt") {
			return asset.BrowserDownloadURL
		}
	}
	return ""
}
