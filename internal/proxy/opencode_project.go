package proxy

import (
	"crypto/sha1"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"9router/proxy/internal/config"
)

// The free-tier gate accounts its quota per x-opencode-project as well as per
// egress and prompt fingerprint. Measured live on 2026-12-10: the shipped CLI
// sends its session's projectID (Project.resolve in anomalyco/opencode) and
// passes, while the same request with the literal project "global" — the
// default decolua/9router's executor sends and this gateway copied — answers
// 429 FreeUsageLimitError. "global" is only Project.ID.global, the id a CLI
// session gets with no directory at all; every real session carries a derived
// id, so the shared global bucket is the one every gateway-shaped client
// draws from and the first to exhaust.
//
// OpenCodeProjectID derives this installation's id the way Project.resolve
// derives a session's, applied to the gateway data directory (the closest
// analogue of the CLI's session directory: one stable, per-installation
// path): a git remote names the project by sha1("git-remote:<host>/<path>"),
// otherwise sha1("directory:<abs path>") — the same formulas the CLI uses, so
// a gateway rooted in a checkout presents the same id the CLI would from
// that checkout.
var (
	openCodeProjectOnce sync.Once
	openCodeProjectID   string
)

// OpenCodeProjectID returns the x-opencode-project value free-lane requests
// carry. It is computed once per process: the data directory does not move
// while the gateway runs.
func OpenCodeProjectID() string {
	openCodeProjectOnce.Do(func() {
		openCodeProjectID = openCodeProjectIDForDir(config.ResolveDataDir())
	})
	return openCodeProjectID
}

func openCodeProjectIDForDir(dir string) string {
	abs, err := filepath.Abs(dir)
	if err == nil {
		dir = abs
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	if id := gitProjectID(dir); id != "" {
		return id
	}
	return directoryProjectID(dir)
}

func directoryProjectID(dir string) string {
	sum := sha1.Sum([]byte("directory:" + dir))
	return fmt.Sprintf("%x", sum)
}

func gitProjectID(dir string) string {
	for {
		marker := filepath.Join(dir, ".git")
		if info, err := os.Stat(marker); err == nil {
			commonDir := marker
			if !info.IsDir() {
				commonDir = gitCommonDir(marker)
			}
			if id := cachedGitProjectID(commonDir); id != "" {
				return id
			}
			if raw, err := os.ReadFile(filepath.Join(commonDir, "config")); err == nil {
				if normalized := normalizeGitRemoteURL(remoteOriginURL(string(raw))); normalized != "" {
					sum := sha1.Sum([]byte("git-remote:" + normalized))
					return fmt.Sprintf("%x", sum)
				}
			}
			return directoryProjectID(dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func cachedGitProjectID(commonDir string) string {
	raw, err := os.ReadFile(filepath.Join(commonDir, "opencode"))
	if err != nil {
		return ""
	}
	value := strings.TrimSpace(string(raw))
	if value == "" || strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return ""
	}
	return value
}

func gitCommonDir(marker string) string {
	raw, err := os.ReadFile(marker)
	if err != nil {
		return filepath.Dir(marker)
	}
	line := strings.TrimSpace(string(raw))
	gitdir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if gitdir == "" || gitdir == line {
		return filepath.Dir(marker)
	}
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(filepath.Dir(marker), gitdir)
	}
	gitdir = filepath.Clean(gitdir)
	if common, err := os.ReadFile(filepath.Join(gitdir, "commondir")); err == nil {
		rel := strings.TrimSpace(string(common))
		if rel != "" {
			if !filepath.IsAbs(rel) {
				rel = filepath.Join(gitdir, rel)
			}
			return filepath.Clean(rel)
		}
	}
	return gitdir
}

var remoteOriginRe = regexp.MustCompile(`(?m)^\[remote "origin"\][^\[]*?^\s*url\s*=\s*(.+)$`)

func remoteOriginURL(configText string) string {
	m := remoteOriginRe.FindStringSubmatch(configText)
	if m == nil {
		return ""
	}
	return strings.TrimSpace(m[1])
}

var scpLikeRemoteRe = regexp.MustCompile(`^([^@/:]+@)?([^/:]+):(.+)$`)

func normalizeGitRemoteURL(raw string) string {
	input := strings.TrimSpace(raw)
	if input == "" {
		return ""
	}
	host, path := "", ""
	if parsed, err := url.Parse(input); err == nil && parsed.Scheme != "" {
		if parsed.Scheme == "file" {
			return ""
		}
		host, path = parsed.Hostname(), parsed.Path
	} else if m := scpLikeRemoteRe.FindStringSubmatch(input); m != nil {
		host, path = m[2], m[3]
	} else {
		return ""
	}
	path = strings.TrimSuffix(strings.TrimLeft(path, "/"), "/")
	path = strings.TrimSuffix(path, ".git")
	path = strings.TrimSuffix(path, "/")
	if host == "" || path == "" {
		return ""
	}
	return strings.ToLower(host) + "/" + path
}
