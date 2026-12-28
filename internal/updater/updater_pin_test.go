package updater

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// opt85: the manifest's advertised version is the pin. A release feed that
// answers a NEWER version must not decide what the manual update installs.
func TestCheckUpdate_ManifestPinBeatsNewerRelease(t *testing.T) {
	payload := bytes.Repeat([]byte("NEWER_BINARY_PAYLOAD"), 200)
	digest := ComputeSHA256(payload)
	assetName := platformBinaryAsset()

	previousVersion := CurrentVersion
	previousAPI := githubReleasesAPI
	t.Cleanup(func() {
		CurrentVersion = previousVersion
		githubReleasesAPI = previousAPI
	})
	CurrentVersion = "1.9.19"

	var base string
	server := releaseServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/version.json":
			w.Header().Set("Content-Type", "application/json")
			json.MarshalWrite(w, map[string]any{
				"downloadUrl":   base + "pinned-asset",
				"latestVersion": "1.9.20",
				"releaseNotes":  "pinned notes",
			})
		case r.URL.Path == "/repos/owner/repo/releases/latest":
			w.Header().Set("Content-Type", "application/json")
			json.MarshalWrite(w, map[string]any{
				"tag_name": "v1.9.21",
				"body":     "feed notes",
				"assets": []map[string]any{
					{"name": assetName, "browser_download_url": base + assetName},
					{"name": checksumsAssetName, "browser_download_url": base + checksumsAssetName},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/"+checksumsAssetName):
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintf(w, "%s  %s\n", digest, assetName)
		default:
			http.NotFound(w, r)
		}
	})
	base = server.URL + "/"

	githubReleasesAPI = server.URL + "/repos/%s/releases/latest"
	t.Setenv("UPDATE_URL", server.URL+"/version.json")
	t.Setenv("UPDATE_REPO", "owner/repo")

	info, err := CheckUpdate(context.Background())
	if err != nil {
		t.Fatalf("CheckUpdate failed: %v", err)
	}
	if info.LatestVersion != "1.9.20" {
		t.Errorf("LatestVersion = %q, want the pinned 1.9.20", info.LatestVersion)
	}
	if info.DownloadURL != base+"pinned-asset" {
		t.Errorf("DownloadURL = %q, want the manifest's pinned asset", info.DownloadURL)
	}
	if info.SHA256 != "" {
		t.Errorf("SHA256 = %q, want empty: the feed's digest verifies 1.9.21, not the pinned 1.9.20", info.SHA256)
	}
	if info.Source != "manifest" {
		t.Errorf("Source = %q, want manifest", info.Source)
	}
	if !info.HasUpdate {
		t.Error("HasUpdate = false, want true")
	}
}

// The pin still takes the feed's digest when the feed describes the SAME
// version — that is the #72 path that fills version.json's missing sha256.
func TestCheckUpdate_ManifestPinFillsDigestFromSameVersionRelease(t *testing.T) {
	payload := bytes.Repeat([]byte("PINNED_BINARY_PAYLOAD"), 200)
	digest := ComputeSHA256(payload)
	assetName := platformBinaryAsset()

	previousVersion := CurrentVersion
	previousAPI := githubReleasesAPI
	t.Cleanup(func() {
		CurrentVersion = previousVersion
		githubReleasesAPI = previousAPI
	})
	CurrentVersion = "1.9.19"

	var base string
	server := releaseServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/version.json":
			w.Header().Set("Content-Type", "application/json")
			json.MarshalWrite(w, map[string]any{
				"latestVersion": "1.9.20",
				"downloadUrl":   base + assetName,
			})
		case r.URL.Path == "/repos/owner/repo/releases/latest":
			w.Header().Set("Content-Type", "application/json")
			json.MarshalWrite(w, map[string]any{
				"tag_name": "v1.9.20",
				"assets": []map[string]any{
					{"name": assetName, "browser_download_url": base + assetName},
					{"name": checksumsAssetName, "browser_download_url": base + checksumsAssetName},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/"+checksumsAssetName):
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintf(w, "%s  %s\n", digest, assetName)
		default:
			http.NotFound(w, r)
		}
	})
	base = server.URL + "/"

	githubReleasesAPI = server.URL + "/repos/%s/releases/latest"
	t.Setenv("UPDATE_URL", server.URL+"/version.json")
	t.Setenv("UPDATE_REPO", "owner/repo")

	info, err := CheckUpdate(context.Background())
	if err != nil {
		t.Fatalf("CheckUpdate failed: %v", err)
	}
	if info.LatestVersion != "1.9.20" {
		t.Errorf("LatestVersion = %q, want the pinned 1.9.20", info.LatestVersion)
	}
	if info.SHA256 != digest {
		t.Errorf("SHA256 = %q, want the feed digest %q", info.SHA256, digest)
	}
	if info.Source != "manifest" {
		t.Errorf("Source = %q, want manifest: the pin is the answer, the feed only fills the digest", info.Source)
	}
}

// Unpinned: no manifest channel at all, so the release feed is the only
// answer and its version installs.
func TestCheckUpdate_ReleaseFeedAnswersWhenManifestAbsent(t *testing.T) {
	previousVersion := CurrentVersion
	previousAPI := githubReleasesAPI
	t.Cleanup(func() {
		CurrentVersion = previousVersion
		githubReleasesAPI = previousAPI
	})
	CurrentVersion = "1.9.19"

	server := releaseServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/owner/repo/releases/latest" {
			w.Header().Set("Content-Type", "application/json")
			json.MarshalWrite(w, map[string]any{
				"tag_name": "v1.9.21",
				"assets": []map[string]any{
					{"name": platformBinaryAsset(), "browser_download_url": "http://" + r.Host + "/" + platformBinaryAsset()},
				},
			})
			return
		}
		http.NotFound(w, r)
	})
	githubReleasesAPI = server.URL + "/repos/%s/releases/latest"
	// A manifest channel that answers nothing (404): an empty value would
	// fall back to the built-in default, which is a live channel.
	t.Setenv("UPDATE_URL", server.URL+"/missing.json")
	t.Setenv("UPDATE_REPO", "owner/repo")

	info, err := CheckUpdate(context.Background())
	if err != nil {
		t.Fatalf("CheckUpdate failed: %v", err)
	}
	if info.LatestVersion != "1.9.21" || info.Source != "github_releases" {
		t.Errorf("unpinned feed answer = %+v, want 1.9.21 from github_releases", info)
	}
}

// #3153: version.json names the release PAGE (`.../releases/latest`), so the
// same-version digest fill must also take the feed's platform asset URL —
// hashing the page's HTML can never match the asset digest.
func TestCheckUpdate_ManifestPinTakesFeedAssetURLForSameVersionDigest(t *testing.T) {
	payload := bytes.Repeat([]byte("PAGE_URL_BINARY_PAYLOAD"), 200)
	digest := ComputeSHA256(payload)
	assetName := platformBinaryAsset()

	previousVersion := CurrentVersion
	previousAPI := githubReleasesAPI
	t.Cleanup(func() {
		CurrentVersion = previousVersion
		githubReleasesAPI = previousAPI
	})
	CurrentVersion = "1.9.20"

	var base string
	server := releaseServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/version.json":
			w.Header().Set("Content-Type", "application/json")
			json.MarshalWrite(w, map[string]any{
				"downloadUrl":   base + "releases/latest",
				"latestVersion": "1.9.21",
			})
		case r.URL.Path == "/repos/owner/repo/releases/latest":
			w.Header().Set("Content-Type", "application/json")
			json.MarshalWrite(w, map[string]any{
				"tag_name": "v1.9.21",
				"assets": []map[string]any{
					{"name": assetName, "browser_download_url": base + assetName},
					{"name": checksumsAssetName, "browser_download_url": base + checksumsAssetName},
				},
			})
		case r.URL.Path == "/"+assetName:
			_, _ = w.Write(payload)
		case strings.HasSuffix(r.URL.Path, "/"+checksumsAssetName):
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintf(w, "%s  %s\n", digest, assetName)
		default:
			http.NotFound(w, r)
		}
	})
	base = server.URL + "/"

	githubReleasesAPI = server.URL + "/repos/%s/releases/latest"
	t.Setenv("UPDATE_URL", server.URL+"/version.json")
	t.Setenv("UPDATE_REPO", "owner/repo")

	info, err := CheckUpdate(context.Background())
	if err != nil {
		t.Fatalf("CheckUpdate failed: %v", err)
	}
	if info.DownloadURL != base+assetName {
		t.Errorf("DownloadURL = %q, want the feed's platform asset %q — the digest verifies bytes at the feed's URL, not the manifest's release page", info.DownloadURL, base+assetName)
	}
	resp, err := http.Get(info.DownloadURL)
	if err != nil {
		t.Fatalf("fetch %s: %v", info.DownloadURL, err)
	}
	defer resp.Body.Close()
	downloaded, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read download: %v", err)
	}
	if got := ComputeSHA256(downloaded); got != info.SHA256 {
		t.Errorf("bytes at DownloadURL hash to %s, digest is %s — the updater would refuse this install", got, info.SHA256)
	}
}

// Pre-1.9.22 clients keep a manifest-supplied downloadUrl verbatim when the
// release feed fills the digest (#3155 only fixes clients that already carry
// it), so a version.json downloadUrl naming the release page makes
// `9router-go update` hash the page HTML and fail with SHA256 mismatch. The
// manifest carries no downloadUrl; the feed supplies the platform asset URL.
func TestVersionJSONLeavesDownloadURLToReleaseFeed(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "version.json"))
	if err != nil {
		t.Fatalf("read version.json: %v", err)
	}
	var manifest struct {
		DownloadURL string `json:"downloadUrl"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("parse version.json: %v", err)
	}
	if manifest.DownloadURL != "" {
		t.Errorf("version.json downloadUrl = %q, want empty: old clients install it verbatim and hash the page HTML", manifest.DownloadURL)
	}
}
