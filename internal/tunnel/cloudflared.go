package tunnel

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/config"
	"9router/proxy/internal/log"
)

// The upstream Node implementation downloads cloudflared into
// `<DATA_DIR>/bin/cloudflared`. This binary resolves the same data dir, so the
// path is shared on purpose: an operator who ran upstream 9router and then
// switched here must not download a second 30 MB binary, and a binary the
// operator placed there by hand must be used rather than replaced.
const (
	binDirName  = "bin"
	binBaseName = "cloudflared"

	// minBinarySize is the floor for a plausible cloudflared. A truncated
	// download or an HTML error page saved as the binary both fail here.
	minBinarySize = 1024 * 1024

	downloadTimeout = 10 * time.Minute
)

// releaseBaseURL is where the official binaries live. It is a variable so a
// test can point at a local file server instead of GitHub.
var releaseBaseURL = "https://github.com/cloudflare/cloudflared/releases/latest/download"

// Seams so tests never download a real binary or spawn a real process.
var (
	binLookPathFn = exec.LookPath
	spawnFn       = spawnCloudflared
	killByPortFn  = killCloudflaredByPort
)

// binaryName is the platform-specific file name: cloudflared.exe on Windows,
// cloudflared everywhere else.
func binaryName() string {
	if runtime.GOOS == "windows" {
		return binBaseName + ".exe"
	}
	return binBaseName
}

// BinPath is where this binary keeps its own copy of cloudflared.
//
// The path is derived from the data dir directly rather than from tunnelDir,
// so isolating one in a test does not silently relocate the other: a test that
// pins the tunnel state must not end up asserting against a bin directory that
// moved with it.
func BinPath() string {
	return filepath.Join(binDir(), binaryName())
}

// binDir is the directory holding the downloaded cloudflared. It sits beside
// the tunnel state under the same data dir, which is what lets the upstream
// Node implementation and this binary share one download.
func binDir() string {
	return filepath.Join(config.ResolveDataDir(), binDirName)
}

// assetName maps the running platform to the release asset. The Windows arm64
// case deliberately falls back to the 386 build, matching upstream: Cloudflare
// publishes no windows-arm64 asset, and the 386 binary runs on arm64 Windows
// through the OS's x86 emulation layer.
func assetName() (string, error) {
	goos, goarch := runtime.GOOS, runtime.GOARCH
	switch goos {
	case "windows":
		switch goarch {
		case "amd64":
			return "cloudflared-windows-amd64.exe", nil
		case "386":
			return "cloudflared-windows-386.exe", nil
		case "arm64":
			return "cloudflared-windows-386.exe", nil
		}
	case "darwin":
		switch goarch {
		case "amd64":
			return "cloudflared-darwin-amd64.tgz", nil
		case "arm64":
			return "cloudflared-darwin-arm64.tgz", nil
		}
	case "linux":
		switch goarch {
		case "amd64":
			return "cloudflared-linux-amd64", nil
		case "arm64":
			return "cloudflared-linux-arm64", nil
		case "386":
			return "cloudflared-linux-386", nil
		}
	}
	return "", fmt.Errorf("tunnel.assetName: unsupported platform %s/%s", goos, goarch)
}

// magicFor returns the leading bytes that identify a valid executable for the
// running platform: MZ for PE, the Mach-O magic pair for darwin, ELF for
// linux. A file that is present but starts with anything else is a failed
// download that was renamed, and must not be executed.
func magicFor() [][]byte {
	switch runtime.GOOS {
	case "windows":
		return [][]byte{{'M', 'Z'}}
	case "darwin":
		// cf fa ed fe (64-bit) and ce fa ed fe (little-endian 32-bit).
		return [][]byte{{0xcf, 0xfa, 0xed, 0xfe}, {0xce, 0xfa, 0xed, 0xfe}}
	default:
		return [][]byte{{0x7f, 'E', 'L', 'F'}}
	}
}

// isValidBinary reports whether path holds a complete, executable file for
// this platform. Size alone is not enough: a truncated download is large, and
// an HTML error page can be too.
func isValidBinary(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() < minBinarySize {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()

	head := make([]byte, 4)
	if _, err := io.ReadFull(f, head); err != nil {
		return false
	}
	// Each magic is a prefix, not a fixed-width field: PE is two bytes (MZ)
	// while Mach-O and ELF are four. Comparing the whole 4-byte read against a
	// 2-byte magic would reject every valid Windows binary.
	for _, magic := range magicFor() {
		if string(head[:len(magic)]) == string(magic) {
			return true
		}
	}
	return false
}

// FindCloudflared resolves the binary to run, preferring one the operator
// already has. PATH first, then the shared data-dir copy. A binary found on
// PATH is trusted as-is: it is the operator's own install, and re-downloading
// over it would discard a version they chose.
func FindCloudflared() string {
	if p, err := binLookPathFn(binBaseName); err == nil && p != "" {
		return p
	}
	if p := BinPath(); isValidBinary(p) {
		return p
	}
	return ""
}

// downloadMu serialises downloads so two concurrent enables cannot write the
// same temp file. A singleflight would also work; a mutex is the boring option
// and the download is not on a hot path.
var downloadMu sync.Mutex

// EnsureCloudflared returns a usable binary path, downloading one when needed.
// It is safe to call concurrently and is idempotent once the binary exists.
func EnsureCloudflared(ctx context.Context) (string, error) {
	if p := FindCloudflared(); p != "" {
		log.Debug("tunnel", "using existing cloudflared", "path", p)
		return p, nil
	}

	downloadMu.Lock()
	defer downloadMu.Unlock()

	// Re-check under the lock: another caller may have finished the download
	// while this one waited.
	if p := FindCloudflared(); p != "" {
		log.Debug("tunnel", "using existing cloudflared", "path", p)
		return p, nil
	}

	if err := os.MkdirAll(binDir(), 0o755); err != nil {
		return "", fmt.Errorf("tunnel.EnsureCloudflared: create bin dir: %w", err)
	}

	asset, err := assetName()
	if err != nil {
		return "", err
	}
	url := releaseBaseURL + "/" + asset
	log.Info("tunnel", "downloading cloudflared", "url", url, "platform", runtime.GOOS+"/"+runtime.GOARCH)

	if strings.HasSuffix(asset, ".tgz") {
		p, err := downloadAndExtract(ctx, url)
		if err != nil {
			log.Error("tunnel", "cloudflared download failed", "url", url, "error", err)
			return "", err
		}
		log.Info("tunnel", "cloudflared installed", "path", p)
		return p, nil
	}
	p, err := downloadBinary(ctx, url, BinPath())
	if err != nil {
		log.Error("tunnel", "cloudflared download failed", "url", url, "error", err)
		return "", err
	}
	log.Info("tunnel", "cloudflared installed", "path", p)
	return p, nil
}

// downloadBinary streams the asset to a temp file next to its destination and
// renames it into place. Writing beside the target keeps the rename on one
// filesystem, so it is atomic rather than a copy that can be interrupted
// half-written.
func downloadBinary(ctx context.Context, url, dest string) (string, error) {
	tmp, err := os.CreateTemp(binDir(), ".cloudflared-*.tmp")
	if err != nil {
		return "", fmt.Errorf("tunnel.downloadBinary: create temp: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // no-op once the rename succeeds

	if err := fetchToFile(ctx, url, tmp); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("tunnel.downloadBinary: close temp: %w", err)
	}
	if !isValidBinary(tmpName) {
		return "", fmt.Errorf("tunnel.downloadBinary: %s is not a valid %s executable", url, runtime.GOOS)
	}
	// 0755 before the rename, so the binary is never briefly present without
	// its execute bit.
	if err := os.Chmod(tmpName, 0o755); err != nil {
		return "", fmt.Errorf("tunnel.downloadBinary: chmod: %w", err)
	}
	if err := os.Rename(tmpName, dest); err != nil {
		return "", fmt.Errorf("tunnel.downloadBinary: install: %w", err)
	}
	return dest, nil
}

// downloadAndExtract handles the macOS .tgz release, which wraps the binary in
// a tarball. The archive is streamed rather than buffered, and only the
// cloudflared member is written out.
func downloadAndExtract(ctx context.Context, url string) (string, error) {
	tmp, err := os.CreateTemp(binDir(), ".cloudflared-*.tgz.tmp")
	if err != nil {
		return "", fmt.Errorf("tunnel.downloadAndExtract: create temp: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if err := fetchToFile(ctx, url, tmp); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("tunnel.downloadAndExtract: close temp: %w", err)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("tunnel.downloadAndExtract: rewind: %w", err)
	}

	dest := BinPath()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return "", fmt.Errorf("tunnel.downloadAndExtract: create binary: %w", err)
	}

	gz, err := gzip.NewReader(tmp)
	if err != nil {
		_ = out.Close()
		_ = os.Remove(dest)
		return "", fmt.Errorf("tunnel.downloadAndExtract: gunzip: %w", err)
	}
	defer func() { _ = gz.Close() }()

	found := false
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			_ = out.Close()
			_ = os.Remove(dest)
			return "", fmt.Errorf("tunnel.downloadAndExtract: untar: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg || filepath.Base(hdr.Name) != binBaseName {
			continue
		}
		if _, err := io.Copy(out, tr); err != nil {
			_ = out.Close()
			_ = os.Remove(dest)
			return "", fmt.Errorf("tunnel.downloadAndExtract: extract: %w", err)
		}
		found = true
		break
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dest)
		return "", fmt.Errorf("tunnel.downloadAndExtract: close binary: %w", err)
	}
	if !found {
		_ = os.Remove(dest)
		return "", fmt.Errorf("tunnel.downloadAndExtract: no %s member in %s", binBaseName, url)
	}
	if !isValidBinary(dest) {
		_ = os.Remove(dest)
		return "", fmt.Errorf("tunnel.downloadAndExtract: extracted binary is not valid for %s", runtime.GOOS)
	}
	return dest, nil
}

// fetchToFile streams url into w, following redirects (the GitHub release URL
// redirects to the CDN) and reporting the byte count on failure so a truncated
// transfer is diagnosable.
func fetchToFile(ctx context.Context, url string, w io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("tunnel.fetchToFile: request: %w", err)
	}
	client := &http.Client{
		// The release URL redirects to objects.githubusercontent.com; the
		// default policy already follows it, but the timeout must cover the
		// whole chain, hence the shared context.
		Timeout: downloadTimeout,
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("tunnel.fetchToFile: %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("tunnel.fetchToFile: %s returned %s", url, resp.Status)
	}

	n, err := io.Copy(w, resp.Body)
	if err != nil {
		return fmt.Errorf("tunnel.fetchToFile: %s after %d bytes: %w", url, n, err)
	}
	if n < minBinarySize {
		return fmt.Errorf("tunnel.fetchToFile: %s returned only %d bytes", url, n)
	}
	return nil
}
