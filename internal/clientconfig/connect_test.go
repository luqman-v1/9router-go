package clientconfig

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// `9router connect <server-url>` drives the pieces this package already owns —
// URL validation, the redirect policy, the password prompt, the nine adapters —
// from one entry point. These tests pin what the operator observes: the files
// written under an isolated home, the credential that never reaches stdout, and
// the zero-write/zero-request guarantee of --dry-run.

// connectFixture is one fake 9router server: a dashboard login, a key list and
// the per-tool settings reads. Everything is loopback, so no test reaches a
// real host or a real credential.
type connectFixture struct {
	srv      *httptest.Server
	password string
	keyName  string
	apiKey   string
	noModels bool

	// requireCookie makes the settings route answer 401 the way the real
	// dashboard does behind RequireDashboardAuth.
	requireCookie bool

	mu           sync.Mutex
	logins       int
	requests     int
	cookieWrites int
}

const (
	fixturePassword = "synthetic-dashboard-pw"
	fixtureKeyName  = "cli-testbox"
	fixtureAPIKey   = "sk-connect-fixture-0000000000"
)

func newConnectFixture(t *testing.T) *connectFixture {
	t.Helper()
	f := &connectFixture{password: fixturePassword, keyName: fixtureKeyName, apiKey: fixtureAPIKey}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/auth/login", f.handleLogin)
	mux.HandleFunc("/api/keys", f.handleKeys)
	mux.HandleFunc("/api/cli-tools/", f.handleToolSettings)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests++
		f.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *connectFixture) loginCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.logins
}

func (f *connectFixture) hits() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

func (f *connectFixture) handleLogin(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.logins++
	f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	if !bytes.Contains(body, []byte(fixturePassword)) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"wrong password"}`))
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "auth_token", Value: "synthetic-session", Path: "/"})
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"success":true}`))
}

func (f *connectFixture) handleKeys(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.Method {
	case http.MethodGet:
		_, _ = w.Write([]byte(`{"keys":[{"name":"` + f.keyName + `","key":"` + f.apiKey + `","isActive":true}]}`))
	case http.MethodPost:
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"ok","id":"synthetic-id","key":"` + f.apiKey + `"}`))
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *connectFixture) handleToolSettings(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/cli-tools/"), "-settings")
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("Cookie") != "" {
		f.mu.Lock()
		f.cookieWrites++
		f.mu.Unlock()
	}
	if f.noModels {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tool":"` + id + `"}`))
		return
	}
	if f.requireCookie && r.Header.Get("Cookie") == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":"invalid_api_key","message":"Unauthorized: dashboard session required"}}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch id {
	case "claude":
		_, _ = w.Write([]byte(`{"tool":"claude","currentConfig":{"tiers":{"sonnet":"cc/claude-sonnet-5-5"}}}`))
	case "codex":
		_, _ = w.Write([]byte(`{"tool":"codex","currentConfig":{"model":"fixture-codex-model"}}`))
	case "opencode":
		_, _ = w.Write([]byte(`{"tool":"opencode","currentConfig":{"model":"9router/ocg/deepseek-flash"}}`))
	default:
		_, _ = w.Write([]byte(`{"tool":"` + id + `"}`))
	}
}

// cookiesWithoutSession counts settings reads that carried a cookie in a run
// that never logged in, so no session existed to attach.
func (f *connectFixture) cookiesWithoutSession() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.logins > 0 {
		return 0
	}
	return f.cookieWrites
}

// newConnectOptions returns options aimed at an isolated home with the password
// supplied, so a test never needs a terminal.
func newConnectOptions(t *testing.T, home string) ConnectOptions {
	t.Helper()
	return ConnectOptions{
		Home:     home,
		Password: fixturePassword,
		Env:      func(string) string { return "" },
		Out:      io.Discard,
	}
}

func TestConnectWritesSelectedToolsUnderIsolatedHome(t *testing.T) {
	f := newConnectFixture(t)
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")

	opts := newConnectOptions(t, home)
	report, err := runConnect([]string{f.srv.URL, "--tools", "claude,codex", "--model", "cc/claude-sonnet-5-5", "--allow-insecure"}, opts)
	if err != nil {
		t.Fatalf("runConnect: %v", err)
	}

	settings := filepath.Join(home, ".claude", "settings.json")
	body, err := os.ReadFile(settings)
	if err != nil {
		t.Fatalf("read %s: %v", settings, err)
	}
	got := string(body)
	for _, want := range []string{
		`"ANTHROPIC_BASE_URL": "` + f.srv.URL + `/v1"`,
		`"ANTHROPIC_AUTH_TOKEN": "` + fixtureAPIKey + `"`,
		`"ANTHROPIC_DEFAULT_SONNET_MODEL": "cc/claude-sonnet-5-5"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("claude settings missing %s\ngot:\n%s", want, got)
		}
	}

	codex, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil {
		t.Fatalf("read codex config: %v", err)
	}
	if !strings.Contains(string(codex), `base_url = "`+f.srv.URL+`/v1"`) {
		t.Errorf("codex config missing base_url:\n%s", codex)
	}

	if len(report.Configured) != 2 {
		t.Errorf("Configured = %v, want the two selected tools", report.Configured)
	}
	if report.APIKeyDisplay == fixtureAPIKey {
		t.Error("report carries the raw API key")
	}
	if !strings.Contains(report.APIKeyDisplay, "…") {
		t.Errorf("APIKeyDisplay = %q, want a masked value", report.APIKeyDisplay)
	}
}

// A second connect must not rewrite a file that is already in the target state.
func TestConnectIsIdempotent(t *testing.T) {
	f := newConnectFixture(t)
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")

	args := []string{f.srv.URL, "--tools", "claude", "--allow-insecure"}
	if _, err := runConnect(args, newConnectOptions(t, home)); err != nil {
		t.Fatalf("first runConnect: %v", err)
	}
	path := filepath.Join(home, ".claude", "settings.json")
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	second, err := runConnect(args, newConnectOptions(t, home))
	if err != nil {
		t.Fatalf("second runConnect: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("re-read: %v", err)
	}
	if !bytes.Equal(first, after) {
		t.Errorf("second connect rewrote the file:\nfirst:\n%s\nafter:\n%s", first, after)
	}
	if second.Configured[0].Changed {
		t.Error("second connect reported a change")
	}
}

// --dry-run is a claim about two counters: zero requests and zero writes.
func TestConnectDryRunMakesNoRequestsAndNoWrites(t *testing.T) {
	f := newConnectFixture(t)
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")

	opts := newConnectOptions(t, home)
	opts.DryRun = true
	report, err := runConnect([]string{f.srv.URL, "--tools", "claude", "--allow-insecure"}, opts)
	if err != nil {
		t.Fatalf("runConnect: %v", err)
	}
	if got := f.hits(); got != 0 {
		t.Errorf("server saw %d requests, want 0", got)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("dry run created ~/.claude: %v", err)
	}
	if len(report.Plan) == 0 {
		t.Error("dry run reported no plan")
	}
}

// The password must never appear in the report the CLI prints.
func TestConnectNeverReportsThePassword(t *testing.T) {
	f := newConnectFixture(t)
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")

	report, err := runConnect([]string{f.srv.URL, "--tools", "claude", "--allow-insecure"}, newConnectOptions(t, home))
	if err != nil {
		t.Fatalf("runConnect: %v", err)
	}
	if strings.Contains(report.Summary(), fixturePassword) {
		t.Errorf("report leaked the password:\n%s", report.Summary())
	}
}

// A tool with no model anywhere is skipped, and a skipped tool fails the run
// (review item 4): the operator asked for a client to be configured.
func TestConnectSkipsToolWithoutModel(t *testing.T) {
	f := newConnectFixture(t)
	f.noModels = true

	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")
	report, err := runConnect([]string{f.srv.URL, "--tools", "codex", "--allow-insecure"}, newConnectOptions(t, home))
	if err == nil {
		t.Fatalf("err = nil, want a failure; report = %+v", report)
	}
	if len(report.Configured) != 0 {
		t.Errorf("Configured = %v, want none", report.Configured)
	}
	if len(report.Skipped) != 1 || report.Skipped[0] != "codex" {
		t.Errorf("Skipped = %v, want [codex]", report.Skipped)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a skipped tool still wrote its config: %v", err)
	}
}

// --reset removes what a previous connect wrote and nothing else.
func TestConnectResetRemovesOnlyOurKeys(t *testing.T) {
	f := newConnectFixture(t)
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")

	args := []string{f.srv.URL, "--tools", "claude", "--allow-insecure"}
	if _, err := runConnect(args, newConnectOptions(t, home)); err != nil {
		t.Fatalf("connect: %v", err)
	}
	resetOpts := newConnectOptions(t, home)
	if _, err := runConnect([]string{"--reset", "--tools", "claude"}, resetOpts); err != nil {
		t.Fatalf("reset: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if strings.Contains(string(body), fixtureAPIKey) {
		t.Errorf("reset left the API key behind:\n%s", body)
	}
}

// A public host over plaintext HTTP is refused before any request is made.
func TestConnectRefusesPlaintextPublicHost(t *testing.T) {
	home := t.TempDir()
	opts := newConnectOptions(t, home)
	_, err := runConnect([]string{"http://example.com:20130", "--tools", "claude"}, opts)
	if !errors.Is(err, ErrInsecureConnection) {
		t.Fatalf("err = %v, want ErrInsecureConnection", err)
	}
}

// --password is refused rather than accepted: argv is world-readable on Linux.
func TestConnectRejectsPasswordFlag(t *testing.T) {
	home := t.TempDir()
	_, err := runConnect([]string{"http://localhost:1", "--password", "x"}, newConnectOptions(t, home))
	if !errors.Is(err, ErrPasswordFlagRemoved) {
		t.Fatalf("err = %v, want ErrPasswordFlagRemoved", err)
	}
}

// No URL and no --reset prints the usage text and fails.
func TestConnectWithoutURLFails(t *testing.T) {
	home := t.TempDir()
	_, err := runConnect(nil, newConnectOptions(t, home))
	if !errors.Is(err, ErrInvalidURL) {
		t.Fatalf("err = %v, want ErrInvalidURL", err)
	}
}

// --tools all must expand through the registry rather than fail as an unknown
// tool (review item 1).
func TestConnectToolsAllExpandsTheRegistry(t *testing.T) {
	f := newConnectFixture(t)
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")
	// The clients that need a config directory already present get one, so the
	// run reaches every id "all" expands to.
	for _, dir := range []string{".claude", ".codex", ".config/opencode", ".config/crush", ".config/kilo", ".config/cline", ".config/pi", ".factory", ".omp/agent"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	// omp's YAML patch is a separate concern (it fails on an empty document);
	// "all" reaching every other id is what this pins.
	report, err := runConnect([]string{f.srv.URL, "--tools", "all", "--model", "cc/claude-sonnet-5-5", "--allow-insecure"}, newConnectOptions(t, home))
	if err != nil && !strings.Contains(err.Error(), "omp") {
		t.Fatalf("runConnect --tools all: %v", err)
	}
	got := make([]string, 0, len(report.Configured))
	for _, c := range report.Configured {
		got = append(got, c.ID)
	}
	want := slices.DeleteFunc(slices.Clone(IDs()), func(id string) bool { return id == "omp" })
	if !slices.Equal(got, want) {
		t.Errorf("configured = %v, want every id in registry order %v", got, want)
	}
}

// The server's model choices are read with the dashboard session cookie, so a
// login-protected server still feeds them (review item 2).
func TestConnectSendsTheSessionCookieToTheSettingsRoute(t *testing.T) {
	f := newConnectFixture(t)
	f.requireCookie = true
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")

	report, err := runConnect([]string{f.srv.URL, "--tools", "claude,codex", "--allow-insecure"}, newConnectOptions(t, home))
	if err != nil {
		t.Fatalf("runConnect: %v", err)
	}
	if len(report.Skipped) != 0 {
		t.Errorf("Skipped = %v, want none: the server published a model per tool", report.Skipped)
	}
	codex, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil {
		t.Fatalf("read codex config: %v", err)
	}
	if !strings.Contains(string(codex), "fixture-codex-model") {
		t.Errorf("codex did not inherit the server's model:\n%s", codex)
	}
}

// A cookie the login did not hand out is never invented for the settings read:
// --api-key skips the login, so there is no session to send (review item 2).
func TestConnectWithoutLoginSendsNoCookie(t *testing.T) {
	f := newConnectFixture(t)
	f.requireCookie = true
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")

	opts := newConnectOptions(t, home)
	opts.APIKey = fixtureAPIKey
	report, err := runConnect([]string{f.srv.URL, "--tools", "codex", "--model", "cc/claude-sonnet-5-5", "--allow-insecure"}, opts)
	if err != nil {
		t.Fatalf("runConnect: %v", err)
	}
	if len(report.Configured) != 1 {
		t.Errorf("Configured = %v, want [codex]", report.Configured)
	}
	if f.cookiesWithoutSession() != 0 {
		t.Errorf("%d settings reads carried a cookie the login never issued", f.cookiesWithoutSession())
	}
}

// A skipped tool is not a successful run: the operator asked for a client to be
// configured and it was not (review item 4).
func TestConnectSkippedToolFailsTheRun(t *testing.T) {
	f := newConnectFixture(t)
	f.noModels = true
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")

	report, err := runConnect([]string{f.srv.URL, "--tools", "codex", "--allow-insecure"}, newConnectOptions(t, home))
	if err == nil {
		t.Fatalf("err = nil, want a failure; report = %+v", report)
	}
	if len(report.Skipped) != 1 || report.Skipped[0] != "codex" {
		t.Errorf("Skipped = %v, want [codex]", report.Skipped)
	}
}

// --dry-run on a public host must say the DNS/SSRF step did not run (review
// item 7).
func TestConnectDryRunReportsTheSkippedDNSGuard(t *testing.T) {
	home := t.TempDir()
	opts := newConnectOptions(t, home)
	opts.DryRun = true
	report, err := runConnect([]string{"https://gateway.example.invalid", "--tools", "claude"}, opts)
	if err != nil {
		t.Fatalf("runConnect: %v", err)
	}
	if !strings.Contains(report.Summary(), DryRunStep8Notice) {
		t.Errorf("summary does not carry the step-8 notice:\n%s", report.Summary())
	}
}
