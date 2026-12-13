package proxy

import (
	"crypto/sha1"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func sha1Hex(s string) string {
	return fmt.Sprintf("%x", sha1.Sum([]byte(s)))
}

func TestNormalizeGitRemoteURL(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"https with .git suffix", "https://github.com/luqman-v1/9router-go.git", "github.com/luqman-v1/9router-go"},
		{"https with trailing slash", "https://github.com/luqman-v1/9router-go/", "github.com/luqman-v1/9router-go"},
		{"https .git with trailing slash", "https://github.com/owner/repo.git/", "github.com/owner/repo"},
		{"ssh url", "ssh://git@github.com/owner/repo.git", "github.com/owner/repo"},
		{"scp-like ssh", "git@github.com:owner/repo.git", "github.com/owner/repo"},
		// Mirrors upstream: URL.parse claims "github.com:" as an opaque
		// scheme with no hostname, so parts() yields nothing and the scp
		// form is never tried.
		{"scp-like without user", "github.com:owner/repo", ""},
		{"host lowercased, path kept", "https://GitHub.COM/Owner/Repo", "github.com/Owner/Repo"},
		{"file url yields nothing", "file:///home/user/repo", ""},
		{"empty yields nothing", "", ""},
		{"garbage yields nothing", "not a remote", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := normalizeGitRemoteURL(tt.raw); got != tt.want {
				t.Errorf("normalizeGitRemoteURL(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestOpenCodeProjectIDForDir(t *testing.T) {
	t.Run("plain directory hashes the resolved path", func(t *testing.T) {
		dir := t.TempDir()
		resolved, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := openCodeProjectIDForDir(dir), sha1Hex("directory:"+resolved); got != want {
			t.Errorf("openCodeProjectIDForDir = %q, want %q", got, want)
		}
	})

	t.Run("git remote names the project", func(t *testing.T) {
		root := t.TempDir()
		writeTestFile(t, filepath.Join(root, ".git", "config"),
			"[remote \"origin\"]\n\turl = https://github.com/luqman-v1/9router-go.git\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n")
		sub := filepath.Join(root, "db")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		want := sha1Hex("git-remote:github.com/luqman-v1/9router-go")
		if got := openCodeProjectIDForDir(sub); got != want {
			t.Errorf("nested dir under git remote = %q, want %q", got, want)
		}
	})

	t.Run("git repo without remote falls back to the root directory hash", func(t *testing.T) {
		root := t.TempDir()
		writeTestFile(t, filepath.Join(root, ".git", "config"), "[core]\n\trepositoryformatversion = 0\n")
		resolved, err := filepath.EvalSymlinks(root)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := openCodeProjectIDForDir(root), sha1Hex("directory:"+resolved); got != want {
			t.Errorf("git repo without remote = %q, want %q", got, want)
		}
	})

	t.Run("cached opencode id file wins over the remote", func(t *testing.T) {
		root := t.TempDir()
		writeTestFile(t, filepath.Join(root, ".git", "config"),
			"[remote \"origin\"]\n\turl = https://github.com/luqman-v1/9router-go.git\n")
		writeTestFile(t, filepath.Join(root, ".git", "opencode"), "cached-project-id\n")
		if got := openCodeProjectIDForDir(root); got != "cached-project-id" {
			t.Errorf("cached id = %q, want cached-project-id", got)
		}
	})
}

func TestOpenCodeProjectIDNeverGlobal(t *testing.T) {
	if id := OpenCodeProjectID(); id == "" || id == "global" {
		t.Errorf("OpenCodeProjectID() = %q, must be a derived id (the gate exhausts the global bucket)", id)
	}
}
