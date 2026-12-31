package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"9router/proxy/internal/log"
)

var selfExecutable = os.Executable

// RecoverInterruptedSwap restores the active binary when a previous
// self-update crashed between moving it aside and installing the new image:
// that swap is rename, rename, rename, so a crash in the middle leaves the
// exec path missing with the only good copy at exec path + ".old". Also drops
// a stale ".new" staging image. Best-effort: a failed restore is surfaced by
// the next update's "backup active binary" error instead.
func RecoverInterruptedSwap() {
	execPath, err := selfExecutable()
	if err != nil {
		return
	}
	// The exec path is the very file that may be missing, so EvalSymlinks can
	// legitimately fail here; the raw path still carries the same ".old" suffix.
	if resolved, err := filepath.EvalSymlinks(execPath); err == nil {
		execPath = resolved
	}
	_ = os.Remove(execPath + ".new")
	if _, err := os.Stat(execPath); err == nil {
		return
	}
	if _, err := os.Stat(execPath + ".old"); err != nil {
		return
	}
	if err := os.Rename(execPath+".old", execPath); err == nil {
		log.Info("updater", "restored active binary after interrupted self-update", "binary", execPath)
	}
}

// PerformSelfUpdate downloads, decompresses (tar.gz/zip if needed), verifies, and safely replaces the active binary.
// The downloaded asset (after archive extraction) is verified against expectedSHA256 before the binary is written
// to disk, and a mismatch aborts the update and keeps the running binary intact.
func PerformSelfUpdate(downloadURL, expectedSHA256 string) error {
	RecoverInterruptedSwap()
	if downloadURL == "" {
		return fmt.Errorf("missing download URL for platform %s_%s", runtime.GOOS, runtime.GOARCH)
	}
	// Renaming over the running executable with no digest is exactly the
	// unverified install this refuses, so it is checked before any request.
	if expectedSHA256 == "" {
		return fmt.Errorf("refusing to install %s: release carries no checksum", downloadURL)
	}

	updateProgressMu.Lock()
	if updateInProgress {
		updateProgressMu.Unlock()
		return fmt.Errorf("update already in progress")
	}
	updateInProgress = true
	updateProgressMu.Unlock()

	defer func() {
		updateProgressMu.Lock()
		updateInProgress = false
		updateProgressMu.Unlock()
	}()

	execPath, err := selfExecutable()
	if err != nil {
		return fmt.Errorf("locate executable path: %w", err)
	}
	execPath, err = filepath.EvalSymlinks(execPath)
	if err != nil {
		return fmt.Errorf("resolve symlink path: %w", err)
	}

	log.Info("updater", "downloading update asset", "url", downloadURL, "target", execPath)

	client := &http.Client{Timeout: 90 * time.Second}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, downloadURL, nil)
	if err != nil {
		return fmt.Errorf("create download request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download binary asset: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download asset returned status %d", resp.StatusCode)
	}

	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, 150<<20)) // 150MB limit
	if err != nil {
		return fmt.Errorf("read downloaded asset: %w", err)
	}

	// Extract executable bytes from archive or raw binary
	binaryBytes, err := extractExecutableBytes(rawBytes, downloadURL)
	if err != nil {
		return fmt.Errorf("extract executable: %w", err)
	}

	actualSHA := ComputeSHA256(binaryBytes)
	if !strings.EqualFold(actualSHA, expectedSHA256) {
		return fmt.Errorf("SHA256 mismatch: expected %s, got %s", expectedSHA256, actualSHA)
	}
	log.Info("updater", "SHA256 checksum verified", "sha256", actualSHA)

	// Create temporary binary file in the target directory
	dir := filepath.Dir(execPath)
	tmpFile, err := os.CreateTemp(dir, ".9router-go-update-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() { _ = os.Remove(tmpPath) }()

	if _, err := tmpFile.Write(binaryBytes); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("write binary to temp file: %w", err)
	}
	// The close result is load-bearing: a short write at flush time would leave
	// a truncated image that the rename below installs over the running binary.
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("flush binary to temp file: %w", err)
	}

	// Ensure executable permissions (0755)
	if err := os.Chmod(tmpPath, 0755); err != nil {
		return fmt.Errorf("chmod executable: %w", err)
	}

	// Replace the running binary. The old image moves aside first so the rename
	// below can restore it if it fails, and the fresh image is then renamed to
	// the real path: renaming over a path this process is still executing from
	// fails on windows, which is the platform that needs it.
	oldPath := execPath + ".old"
	newPath := execPath + ".new"
	_ = os.Remove(oldPath)
	_ = os.Remove(newPath)

	if err := os.Rename(execPath, oldPath); err != nil {
		return fmt.Errorf("backup active binary: %w", err)
	}

	if err := os.Rename(tmpPath, newPath); err != nil {
		_ = os.Rename(oldPath, execPath)
		return fmt.Errorf("stage updated binary: %w", err)
	}

	if err := os.Rename(newPath, execPath); err != nil {
		_ = os.Rename(oldPath, execPath)
		_ = os.Remove(newPath)
		return fmt.Errorf("swap binary asset: %w", err)
	}

	_ = os.Remove(oldPath)
	log.Info("updater", "self-update applied successfully!", "binary", execPath)
	return nil
}

// maxExtractedEntryBytes caps a single extracted archive entry so a crafted
// tar/zip bomb cannot exhaust memory before SHA-256 verification runs.
var maxExtractedEntryBytes int64 = 150 << 20

var errArchiveEntryTooLarge = errors.New("archive entry exceeds maximum extracted size")

func readBoundedArchiveEntry(r io.Reader, limit int64) ([]byte, error) {
	if limit <= 0 {
		limit = maxExtractedEntryBytes
	}
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w (%d bytes)", errArchiveEntryTooLarge, limit)
	}
	return data, nil
}

// extractExecutableBytes handles .tar.gz, .zip, and raw binaries.
// Uses a scoring heuristic to prefer the actual executable binary over
// README, LICENSE, checksum, or other non-executable files in the archive.
func extractExecutableBytes(data []byte, filenameOrURL string) ([]byte, error) {
	lower := strings.ToLower(filenameOrURL)

	// 1. Handle .tar.gz or .tgz (or gzip magic bytes)
	if strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz") || isGzip(data) {
		gzReader, err := gzip.NewReader(bytes.NewReader(data))
		if err == nil {
			defer func() { _ = gzReader.Close() }()
			tarReader := tar.NewReader(gzReader)
			var best []byte
			bestScore := 0
			for {
				header, err := tarReader.Next()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					return nil, fmt.Errorf("read tar entry: %w", err)
				}
				if header.Typeflag != tar.TypeReg {
					continue
				}
				if header.Size > maxExtractedEntryBytes {
					return nil, fmt.Errorf("tar entry %q: %w (%d > %d bytes)", header.Name, errArchiveEntryTooLarge, header.Size, maxExtractedEntryBytes)
				}
				extracted, err := readBoundedArchiveEntry(tarReader, maxExtractedEntryBytes)
				if err != nil {
					if errors.Is(err, errArchiveEntryTooLarge) {
						return nil, fmt.Errorf("tar entry %q: %w", header.Name, err)
					}
					continue
				}
				score := scoreArchiveEntry(header.Name, extracted)
				if score > bestScore {
					bestScore = score
					best = extracted
				}
			}
			if bestScore >= 3 && len(best) > 1024 {
				return best, nil
			}
		}
	}

	// 2. Handle .zip (or ZIP magic bytes)
	if strings.HasSuffix(lower, ".zip") || isZip(data) {
		zipReader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err == nil {
			var best []byte
			bestScore := 0
			for _, file := range zipReader.File {
				if file.FileInfo().IsDir() {
					continue
				}
				if file.UncompressedSize64 > uint64(maxExtractedEntryBytes) {
					return nil, fmt.Errorf("zip entry %q: %w (%d > %d bytes)", file.Name, errArchiveEntryTooLarge, file.UncompressedSize64, maxExtractedEntryBytes)
				}
				rc, err := file.Open()
				if err != nil {
					continue
				}
				extracted, err := readBoundedArchiveEntry(rc, maxExtractedEntryBytes)
				_ = rc.Close()
				if err != nil {
					if errors.Is(err, errArchiveEntryTooLarge) {
						return nil, fmt.Errorf("zip entry %q: %w", file.Name, err)
					}
					continue
				}
				score := scoreArchiveEntry(file.Name, extracted)
				if score > bestScore {
					bestScore = score
					best = extracted
				}
			}
			if bestScore >= 3 && len(best) > 1024 {
				return best, nil
			}
		}
	}

	// 3. Raw executable binary — apply magic byte check
	if isELF(data) || isMachO(data) || isPE(data) {
		return data, nil
	}
	return data, nil
}

func scoreArchiveEntry(name string, content []byte) int {
	score := 0
	low := strings.ToLower(name)

	// Prefer entries containing the project name over generic files
	if strings.Contains(low, "9router-go") || strings.Contains(low, "9router_go") {
		score += 10
	}

	// Match target OS
	if strings.Contains(low, runtime.GOOS) {
		score += 3
	}

	// Match target architecture
	for _, a := range archAliases(runtime.GOARCH) {
		if strings.Contains(low, strings.ToLower(a)) {
			score += 3
			break
		}
	}

	// Penalize non-executable extensions
	if strings.HasSuffix(low, ".md") || strings.HasSuffix(low, ".txt") ||
		strings.HasSuffix(low, ".sha256") || strings.HasSuffix(low, ".md5") ||
		strings.HasSuffix(low, ".yaml") || strings.HasSuffix(low, ".yml") ||
		strings.HasSuffix(low, ".json") || strings.HasSuffix(low, ".toml") {
		score -= 5
	}

	// Penalize well-known doc/asset names
	base := strings.TrimSuffix(low, ".exe")
	if base == "readme" || base == "license" || base == "changelog" ||
		base == "contributing" || base == "version" || base == "manifest" {
		score -= 10
	}

	// Bonus for executable magic bytes
	if isELF(content) || isMachO(content) || isPE(content) {
		score += 8
	}

	return score
}

func isELF(data []byte) bool {
	return len(data) > 4 && data[0] == 0x7f && data[1] == 'E' && data[2] == 'L' && data[3] == 'F'
}

func isMachO(data []byte) bool {
	if len(data) < 8 {
		return false
	}
	// Mach-O 32-bit (MH_MAGIC / MH_CIGAM)
	if data[0] == 0xfe && data[1] == 0xed && data[2] == 0xfa && data[3] == 0xce {
		return true
	}
	if data[0] == 0xce && data[1] == 0xfa && data[2] == 0xed && data[3] == 0xfe {
		return true
	}
	// Mach-O 64-bit (MH_MAGIC_64 / MH_CIGAM_64)
	if data[0] == 0xfe && data[1] == 0xed && data[2] == 0xfa && data[3] == 0xcf {
		return true
	}
	if data[0] == 0xcf && data[1] == 0xfa && data[2] == 0xed && data[3] == 0xfe {
		return true
	}
	return false
}

func isPE(data []byte) bool {
	return len(data) > 2 && data[0] == 'M' && data[1] == 'Z'
}

func isGzip(data []byte) bool {
	return len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b
}

func isZip(data []byte) bool {
	return len(data) >= 4 && data[0] == 'P' && data[1] == 'K' && data[2] == 0x03 && data[3] == 0x04
}

// ComputeSHA256 returns hex-encoded sha256 checksum of data.
func ComputeSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
