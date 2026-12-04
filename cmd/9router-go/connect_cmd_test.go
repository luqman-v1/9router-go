package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/urfave/cli/v2"
)

// runConnectCLI drives the real connect command with its own writer, so a test
// sees exactly what the CLI prints and the exit code it returns.
func runConnectCLI(t *testing.T, out *bytes.Buffer, argv ...string) error {
	t.Helper()
	app := &cli.App{Writer: out, Commands: []*cli.Command{connectCommand()}}
	return app.Run(append([]string{"9router"}, argv...))
}

// connectResetFixture is a loopback stand-in for a 9router dashboard: a login
// that issues a session cookie, a key list, and an empty per-tool settings read.
func connectResetFixture(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "auth_token", Value: "synthetic-session", Path: "/"})
			_, _ = w.Write([]byte(`{"success":true}`))
		case "/api/keys":
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"key":"sk-cli-reset-000000000000"}`))
				return
			}
			_, _ = w.Write([]byte(`{"keys":[{"name":"cli-testbox","key":"sk-cli-reset-000000000000","isActive":true}]}`))
		default:
			_, _ = w.Write([]byte(`{"currentConfig":{}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// --reset prints its summary once, and prints no "restart"/"undo" trailer: the
// summary is the CLI's one render path (review item 5).
func TestConnectResetPrintsTheSummaryOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", home)
	srv := connectResetFixture(t)
	t.Setenv("NINE_ROUTER_PASSWORD", "synthetic-dashboard-pw")

	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	var out bytes.Buffer
	if err := runConnectCLI(t, &out, "connect", srv.URL, "--tools", "claude", "--allow-insecure"); err != nil {
		t.Fatalf("connect: %v", err)
	}
	if !strings.Contains(out.String(), "Undo with:") {
		t.Fatalf("connect path lost its undo hint:\n%s", out.String())
	}

	out.Reset()
	if err := runConnectCLI(t, &out, "connect", "--reset", "--tools", "claude"); err != nil {
		t.Fatalf("reset: %v", err)
	}
	got := out.String()
	if n := strings.Count(got, "claude"); n != 1 {
		t.Errorf("summary printed %d times:\n%s", n, got)
	}
	for _, unwanted := range []string{"Restart the tools", "Undo with:", "export OPENAI_BASE_URL"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("reset path printed %q:\n%s", unwanted, got)
		}
	}
}

// A run that skipped a tool exits non-zero, so a script notices (review item 4).
func TestConnectCLISkippedToolExitsNonZero(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", home)
	srv := connectResetFixture(t)
	t.Setenv("NINE_ROUTER_PASSWORD", "synthetic-dashboard-pw")

	var out bytes.Buffer
	err := runConnectCLI(t, &out, "connect", srv.URL, "--tools", "codex", "--allow-insecure")
	if err == nil {
		t.Fatalf("err = nil, want a non-zero exit; output:\n%s", out.String())
	}
	// urfave's App.Run handles the ExitCoder itself (it prints the message and
	// exits), so the contract a caller sees is simply a non-nil error.
	if err.Error() == "" {
		t.Errorf("err has no message")
	}
}

// --help/-h print the flag table and make no request, and the flags are
// accepted on either side of the URL.
func TestConnectHelpAndFlagOrder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", home)

	for _, argv := range [][]string{
		{"connect", "--help"},
		{"connect", "-h"},
	} {
		var out bytes.Buffer
		if err := runConnectCLI(t, &out, argv...); err != nil {
			t.Fatalf("%v: %v", argv, err)
		}
		if !strings.Contains(out.String(), "--allow-insecure") {
			t.Errorf("%v did not print the flag table:\n%s", argv, out.String())
		}
	}

	// A URL first, flags after: the parser must still see them.
	var out bytes.Buffer
	err := runConnectCLI(t, &out, "connect", "http://127.0.0.1:9", "--dry-run", "--tools", "claude", "--allow-insecure")
	if err != nil {
		t.Fatalf("flags after the URL: %v", err)
	}
	if !strings.Contains(out.String(), "plan:") {
		t.Errorf("dry run after the URL printed no plan:\n%s", out.String())
	}
}
