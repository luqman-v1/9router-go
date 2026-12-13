package updater

import "testing"

// A release that does not carry the running platform must offer no installable
// asset. The old fallback returned the first non-checksum asset, so a freebsd
// build was offered the windows binary and self-update renamed it over itself.
func TestMatchReleaseAssetHasNoForeignPlatformFallback(t *testing.T) {
	assets := []releaseAsset{
		{Name: "9router-go-tray-freebsd-amd64.exe", BrowserDownloadURL: "url-tray-freebsd-amd64"},
		{Name: "9router-go_windows_amd64.zip", BrowserDownloadURL: "url-windows-amd64"},
		{Name: "9router-go_linux_amd64.tar.gz", BrowserDownloadURL: "url-linux-amd64"},
		{Name: "SHA256SUMS.txt", BrowserDownloadURL: "url-checksums"},
	}

	if got := matchReleaseAsset(assets, "freebsd", "amd64"); got != "" {
		t.Fatalf("matchReleaseAsset(freebsd, amd64) = %q, want no asset", got)
	}
}
