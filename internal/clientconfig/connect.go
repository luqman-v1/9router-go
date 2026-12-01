package clientconfig

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"9router/proxy/internal/atomicfile"
	"9router/proxy/internal/constants"
)

// The `connect` runner: one command that points the local CLI tools at a
// 9router server. It owns no new mechanism — URL validation, the redirect
// policy, the password prompt, the atomic write path and the nine adapters all
// already exist here — it only sequences them.
//
// Two invariants shape the whole file:
//
//   - Nothing is written that the operator did not ask for. A run writes only
//     the selected clients' own config files; the saved password is written
//     only under --save, and --dry-run writes nothing at all.
//   - The password and the API key never reach the report. The report carries a
//     masked key, and every error is built from the sentinels in
//     connect_errors.go, which name the fault and never the secret.

// ConnectOptions are the inputs a caller supplies. Every field has a safe zero
// value: no dry-run, no insecure allowance, the real SSRF guard, os.Stdin.
type ConnectOptions struct {
	// Home is the directory the client paths resolve against. Empty means
	// os.UserHomeDir; tests set t.TempDir() so a run never touches the
	// developer's own ~/.claude (§9 of the schema matrix).
	Home string

	// Password is the dashboard password. Empty means prompt on a terminal,
	// else NINE_ROUTER_PASSWORD. It is never taken from argv.
	Password string

	// APIKey skips login and key lookup entirely.
	APIKey string

	// KeyName is the key to reuse or create. Empty means "cli-<hostname>".
	KeyName string

	// Env reads an environment variable. nil means os.Getenv.
	Env func(string) string

	// Stdin is the terminal the prompt reads from. nil means os.Stdin.
	Stdin *os.File

	// IsTTY reports whether Stdin is a terminal. nil means ask the platform.
	IsTTY func() bool

	// Out receives the human-readable lines. nil means io.Discard, so a
	// library caller gets no output unless it asks.
	Out io.Writer

	// DryRun performs no request and no write; the plan is reported instead.
	DryRun bool

	// AllowInsecure permits plaintext HTTP to a loopback host only.
	AllowInsecure bool

	// AssertPublic is the step-8 seam. nil means the production guard.
	AssertPublic AssertPublicFunc

	// Transport is the RoundTripper seam. nil means http.DefaultTransport.
	Transport http.RoundTripper
}

// ToolResult is what one client's write did.
type ToolResult struct {
	ID      string
	Changed bool
	Backups []string
}

// ConnectReport is what the run did, in the only terms the CLI prints.
type ConnectReport struct {
	BaseURL string

	// APIKeyDisplay is masked. The raw key is never a field here, so no
	// caller can print it by accident.
	APIKeyDisplay string

	Configured []ToolResult
	Skipped    []string
	Failed     []string

	// Plan is the dry-run rendering: one line per file the run would write.
	Plan []string

	// SavedPasswordFile is set only when --save wrote one.
	SavedPasswordFile string
}

// Summary renders the report. It is the single place the CLI turns a report
// into text, so the "never the password" property is checked in one place.
func (r ConnectReport) Summary() string {
	var b strings.Builder
	if r.BaseURL != "" {
		fmt.Fprintf(&b, "   Base URL: %s\n", r.BaseURL)
	}
	if r.APIKeyDisplay != "" {
		fmt.Fprintf(&b, "   API key: %s\n", r.APIKeyDisplay)
	}
	for _, t := range r.Configured {
		fmt.Fprintf(&b, "   ✅ %s%s\n", t.ID, changedNote(t.Changed))
	}
	for _, s := range r.Skipped {
		fmt.Fprintf(&b, "   ⏭  %s: no model on the server — skipped (pass --model <model>)\n", s)
	}
	for _, f := range r.Failed {
		fmt.Fprintf(&b, "   ❌ %s\n", f)
	}
	for _, p := range r.Plan {
		fmt.Fprintf(&b, "   plan: %s\n", p)
	}
	if r.SavedPasswordFile != "" {
		fmt.Fprintf(&b, "   saved password: %s (plain text, mode 600)\n", r.SavedPasswordFile)
	}
	return b.String()
}

func changedNote(changed bool) string {
	if !changed {
		return " (already configured)"
	}
	return ""
}

// connectArgs is the parsed command line.
type connectArgs struct {
	url           string
	tools         []string
	model         string
	tiers         map[string]string
	apiKey        string
	keyName       string
	reset         bool
	save          bool
	allowInsecure bool
}

// parseConnectArgs reads the command line. A password flag is refused by
// RejectPasswordFlag before this runs; the value is never stored.
func parseConnectArgs(argv []string) (connectArgs, error) {
	out := connectArgs{tiers: map[string]string{}}
	tierFlags := map[string]string{"fable": "fable", "opus": "opus", "sonnet": "sonnet", "haiku": "haiku"}
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		next := func() (string, error) {
			if i+1 >= len(argv) {
				return "", fmt.Errorf("%w: missing value for %s", ErrInvalidURL, a)
			}
			i++
			return argv[i], nil
		}
		switch {
		case a == "--":
			return out, nil
		case a == "--reset":
			out.reset = true
		case a == "--save":
			out.save = true
		case a == "--dry-run":
			// Dry-run is an Options field: the CLI sets it from its own flag
			// table, a test from ConnectOptions.
			continue
		case a == "--allow-insecure":
			out.allowInsecure = true
		case a == "--tools":
			v, err := next()
			if err != nil {
				return out, err
			}
			out.tools = strings.Split(v, ",")
		case a == "--model":
			v, err := next()
			if err != nil {
				return out, err
			}
			out.model = v
		case a == "--api-key":
			v, err := next()
			if err != nil {
				return out, err
			}
			out.apiKey = v
		case a == "--key-name":
			v, err := next()
			if err != nil {
				return out, err
			}
			out.keyName = v
		case strings.HasPrefix(a, "--") && strings.Contains(a, "="):
			name, v, _ := strings.Cut(a, "=")
			if tier, ok := tierFlags[strings.TrimPrefix(name, "--")]; ok {
				out.tiers[tier] = v
				continue
			}
			return out, fmt.Errorf("%w: unknown option %q", ErrInvalidURL, name)
		case strings.HasPrefix(a, "--"):
			if tier, ok := tierFlags[strings.TrimPrefix(a, "--")]; ok {
				v, err := next()
				if err != nil {
					return out, err
				}
				out.tiers[tier] = v
				continue
			}
			return out, fmt.Errorf("%w: unknown option %q", ErrInvalidURL, a)
		case strings.HasPrefix(a, "-"):
			return out, fmt.Errorf("%w: unknown option %q", ErrInvalidURL, a)
		case out.url == "":
			out.url = a
		default:
			return out, fmt.Errorf("%w: unexpected argument %q", ErrInvalidURL, a)
		}
	}
	return out, nil
}

// RunConnect is the whole command, exported for cmd/9router-go. argv is the
// option list without the binary name; a test passes a fixture URL and an
// isolated home.
func RunConnect(argv []string, opts ConnectOptions) (ConnectReport, error) {
	return runConnect(argv, opts)
}

func runConnect(argv []string, opts ConnectOptions) (ConnectReport, error) {
	if err := RejectPasswordFlag(argv); err != nil {
		return ConnectReport{}, err
	}
	args, err := parseConnectArgs(argv)
	if err != nil {
		return ConnectReport{}, err
	}
	if args.url == "" && !args.reset {
		return ConnectReport{}, fmt.Errorf("%w: 9router connect <server-url>", ErrInvalidURL)
	}

	names := args.tools
	if len(names) == 0 {
		names = []string{"claude"}
	}
	adapters := make([]Adapter, 0, len(names))
	for _, n := range names {
		a, err := Resolve(n)
		if err != nil {
			return ConnectReport{}, err
		}
		adapters = append(adapters, a)
	}

	home := opts.Home
	if home == "" {
		h, err := homeDir()
		if err != nil {
			return ConnectReport{}, err
		}
		home = h
	}

	if args.reset {
		return runConnectReset(adapters, home, opts.Out)
	}

	endpoint, err := ValidateConnectURL(args.url, ConnectURLOptions{
		AllowInsecure: opts.AllowInsecure || args.allowInsecure,
		DryRun:        opts.DryRun,
		AssertPublic:  opts.AssertPublic,
	})
	if err != nil {
		return ConnectReport{}, err
	}
	server := endpoint.URL.String()
	report := ConnectReport{BaseURL: withV1(server)}

	if opts.DryRun {
		report.Plan = connectPlan(adapters, home, server)
		return report, nil
	}

	client := NewConnectClient(opts.Transport, endpoint, opts.AssertPublic)
	apiKey := strings.TrimSpace(opts.APIKey)
	if apiKey == "" {
		apiKey, report, err = connectLogin(client, server, args, opts, report)
		if err != nil {
			return report, err
		}
	}
	report.APIKeyDisplay = maskConnectKey(apiKey)

	// The server's own model choices are best-effort: a server that will not
	// answer the dashboard route leaves the tables empty, which is the "keep
	// the client's own default" case.
	serverModels := connectServerModels(client, server, adapters)

	shared := serverModels["opencode"]
	for _, a := range adapters {
		model := args.model
		if model == "" {
			model = serverModels[a.ID()]
		}
		if model == "" {
			model = shared
		}
		if needsConnectModel(a) && strings.TrimSpace(model) == "" {
			report.Skipped = append(report.Skipped, a.ID())
			continue
		}
		o := Options{
			Home:        home,
			BaseURL:     server,
			APIKey:      apiKey,
			Model:       strings.TrimSpace(model),
			Tiers:       args.tiers,
			ServerTiers: connectClaudeTiers(client, server),
		}
		res, err := a.Apply(o)
		if err != nil {
			report.Failed = append(report.Failed, a.ID()+": "+err.Error())
			continue
		}
		report.Configured = append(report.Configured, ToolResult{ID: a.ID(), Changed: res.Changed, Backups: res.Backups})
	}
	if len(report.Failed) > 0 {
		return report, fmt.Errorf("connect: %d tool(s) failed: %s", len(report.Failed), strings.Join(report.Failed, "; "))
	}
	return report, nil
}

// needsConnectModel reports whether a client cannot be configured without a
// model id. claude takes its models per tier, and omp discovers every model the
// server publishes, so neither needs one.
func needsConnectModel(a Adapter) bool {
	id := a.ID()
	return id != "claude" && id != "omp"
}

func runConnectReset(adapters []Adapter, home string, out io.Writer) (ConnectReport, error) {
	var report ConnectReport
	for _, a := range adapters {
		res, err := a.Reset(Options{Home: home})
		if err != nil {
			report.Failed = append(report.Failed, a.ID()+": "+err.Error())
			continue
		}
		if res.Changed {
			report.Configured = append(report.Configured, ToolResult{ID: a.ID(), Changed: true, Backups: res.Backups})
		}
	}
	_, _ = fmt.Fprint(out, report.Summary())
	if len(report.Failed) > 0 {
		return report, fmt.Errorf("connect --reset: %d tool(s) failed", len(report.Failed))
	}
	return report, nil
}

// connectPlan renders what a run would write without touching the disk. A
// client whose config directory does not exist yet has nothing to plan.
func connectPlan(adapters []Adapter, home, server string) []string {
	var out []string
	for _, a := range adapters {
		plans, err := a.Plan(Options{Home: home, BaseURL: server})
		if err != nil {
			continue
		}
		for _, p := range plans {
			for _, e := range p.Edits {
				out = append(out, p.File.Path+": "+strings.Join(e.KeyPath, "."))
			}
		}
	}
	return out
}

// connectLogin runs the dashboard login and returns the API key to use. The
// saved password is written only when --save was given.
func connectLogin(client *http.Client, server string, args connectArgs, opts ConnectOptions, report ConnectReport) (string, ConnectReport, error) {
	password := opts.Password
	saved := ""
	if password == "" {
		password = connectSavedPassword(server, opts.Env)
		if password != "" {
			saved = password
		}
	}
	if password == "" {
		pw, err := ReadConnectPassword(PasswordOptions{
			Env:   opts.Env,
			Stdin: opts.Stdin,
			IsTTY: opts.IsTTY,
			Warn:  opts.Out,
		})
		if err != nil {
			return "", report, err
		}
		password = pw
	}

	cookie, err := connectDoLogin(client, server, password)
	if err != nil {
		if saved != "" {
			return "", report, fmt.Errorf("%w (saved password may be stale; delete %s or pass %s)",
				err, connectSavedPath(opts.Env), PasswordEnvVar)
		}
		return "", report, err
	}
	if args.save && password != saved {
		path, err := connectSavePassword(server, password, opts.Env)
		if err != nil {
			return "", report, err
		}
		report.SavedPasswordFile = path
	}

	name := args.keyName
	if name == "" {
		name = connectDefaultKeyName(opts.Env)
	}
	key, err := connectGetOrCreateKey(client, server, cookie, name)
	if err != nil {
		return "", report, err
	}
	return key, report, nil
}

// connectDoLogin posts the password and returns the session cookie. The body is
// JSON, so the redirect policy's body check is what keeps the password from
// following a cross-origin hop.
func connectDoLogin(client *http.Client, server, password string) (string, error) {
	body, err := json.Marshal(struct {
		Password string `json:"password"`
	}{Password: password})
	if err != nil {
		return "", fmt.Errorf("%w: encode login: %w", ErrInvalidURL, err)
	}
	req, err := http.NewRequest(http.MethodPost, server+"/api/auth/login", strings.NewReader(string(body)))
	if err != nil {
		return "", fmt.Errorf("%w: build login: %w", ErrInvalidURL, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := DoConnect(client, req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: login failed (%d)", ErrInvalidURL, resp.StatusCode)
	}
	for _, c := range resp.Cookies() {
		if c.Name == "auth_token" && c.Value != "" {
			return "auth_token=" + c.Value, nil
		}
	}
	return "", fmt.Errorf("%w: login returned no session cookie", ErrInvalidURL)
}

// connectGetOrCreateKey reuses the named key when the server lists it,
// otherwise creates it. Only the name travels; the key never leaves the
// response body.
func connectGetOrCreateKey(client *http.Client, server, cookie, name string) (string, error) {
	status, body, err := connectRequest(client, http.MethodGet, server+"/api/keys", cookie, nil)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("%w: listing API keys failed (%d)", ErrInvalidURL, status)
	}
	var list struct {
		Keys []struct {
			Name     string `json:"name"`
			Key      string `json:"key"`
			IsActive *bool  `json:"isActive"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return "", fmt.Errorf("%w: parse key list: %w", ErrInvalidURL, err)
	}
	for _, k := range list.Keys {
		if k.Name == name && k.Key != "" && (k.IsActive == nil || *k.IsActive) {
			return k.Key, nil
		}
	}
	payload, err := json.Marshal(struct {
		Name string `json:"name"`
	}{Name: name})
	if err != nil {
		return "", fmt.Errorf("%w: encode key create: %w", ErrInvalidURL, err)
	}
	status, body, err = connectRequest(client, http.MethodPost, server+"/api/keys", cookie, payload)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK && status != http.StatusCreated {
		return "", fmt.Errorf("%w: creating API key failed (%d)", ErrInvalidURL, status)
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.Key == "" {
		return "", fmt.Errorf("%w: created key carried no secret", ErrInvalidURL)
	}
	return created.Key, nil
}

// connectServerModels reads the model choices the operator already made on the
// server. Only model ids are taken — never the server's baseUrl or apiKey,
// which belong to that host.
func connectServerModels(client *http.Client, server string, adapters []Adapter) map[string]string {
	out := map[string]string{}
	const cookie = "" // dashboard routes need the session cookie, which only the login path has
	for _, a := range adapters {
		id := a.ID()
		if id != "claude" && id != "opencode" {
			continue
		}
		status, body, err := connectRequest(client, http.MethodGet, server+"/api/cli-tools/"+id+"-settings", cookie, nil)
		if err != nil || status != http.StatusOK {
			continue
		}
		var resp struct {
			CurrentConfig struct {
				Model string `json:"model"`
			} `json:"currentConfig"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			continue
		}
		if m := strings.TrimPrefix(resp.CurrentConfig.Model, "9router/"); m != "" {
			out[id] = m
		}
	}
	return out
}

// connectClaudeTiers reads the four Claude tier models the server has set.
func connectClaudeTiers(client *http.Client, server string) map[string]string {
	out := map[string]string{}
	status, body, err := connectRequest(client, http.MethodGet, server+"/api/cli-tools/claude-settings", "", nil)
	if err != nil || status != http.StatusOK {
		return out
	}
	var resp struct {
		CurrentConfig struct {
			Tiers map[string]string `json:"tiers"`
		} `json:"currentConfig"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return out
	}
	for k, v := range resp.CurrentConfig.Tiers {
		if strings.TrimSpace(v) != "" {
			out[k] = v
		}
	}
	return out
}

// connectAvailableModels lists the server's model ids, or nil when the server
// would not answer. A nil set means "unknown", never "nothing exists".
func connectAvailableModels(client *http.Client, server string) map[string]bool {
	status, body, err := connectRequest(client, http.MethodGet, server+"/v1/models", "", nil)
	if err != nil || status != http.StatusOK {
		return nil
	}
	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil
	}
	out := make(map[string]bool, len(resp.Data))
	for _, m := range resp.Data {
		out[m.ID] = true
	}
	return out
}

// connectRequest is the one send path: build, send through DoConnect, drain.
func connectRequest(client *http.Client, method, rawURL, cookie string, body []byte) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		rdr = strings.NewReader(string(body))
	}
	req, err := http.NewRequest(method, rawURL, rdr)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: build request: %w", ErrInvalidURL, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := DoConnect(client, req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: read response: %w", ErrInvalidURL, err)
	}
	return resp.StatusCode, b, nil
}

// maskConnectKey never reveals the middle of the key.
func maskConnectKey(key string) string {
	if key == "" {
		return ""
	}
	r := []rune(key)
	if len(r) <= 12 {
		return "****"
	}
	return string(r[:6]) + "…" + string(r[len(r)-4:])
}

// connectDefaultKeyName is "cli-<hostname>", capped so a long hostname cannot
// produce a name the server refuses.
func connectDefaultKeyName(env func(string) string) string {
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		host = "localhost"
	}
	name := "cli-" + host
	if len(name) > 64 {
		name = name[:64]
	}
	return name
}

// connectSavedPath is the dotenv file --save writes. DATA_DIR wins so a
// container and the CLI agree on one location.
func connectSavedPath(env func(string) string) string {
	if env == nil {
		env = os.Getenv
	}
	if dir := strings.TrimSpace(env("DATA_DIR")); dir != "" {
		return filepath.Join(dir, "connect.env")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".9router", "connect.env")
	}
	return filepath.Join(home, ".9router", "connect.env")
}

// connectSavedPassword returns the stored password only for the server it was
// saved against, so a password is never sent to a different host.
func connectSavedPassword(server string, env func(string) string) string {
	if env == nil {
		env = os.Getenv
	}
	b, err := os.ReadFile(connectSavedPath(env))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		if strings.TrimSpace(k) != "NINE_ROUTER_SERVER" {
			continue
		}
		var saved string
		if err := json.Unmarshal([]byte(strings.TrimSpace(v)), &saved); err != nil {
			saved = strings.TrimSpace(v)
		}
		if saved != server {
			return ""
		}
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || strings.TrimSpace(k) != PasswordEnvVar {
			continue
		}
		var pw string
		if err := json.Unmarshal([]byte(strings.TrimSpace(v)), &pw); err != nil {
			pw = strings.TrimSpace(v)
		}
		return pw
	}
	return ""
}

// connectSavePassword writes the server-bound dotenv file, owner-only. It is
// the only unsolicited-looking write in the command, which is why it happens
// only under --save.
func connectSavePassword(server, password string, env func(string) string) (string, error) {
	path := connectSavedPath(env)
	body := "NINE_ROUTER_SERVER=" + jsonQuote(server) + "\n" + PasswordEnvVar + "=" + jsonQuote(password) + "\n"
	if err := atomicfile.WriteFile(path, []byte(body), os.FileMode(constants.FilePermKey)); err != nil {
		return "", fmt.Errorf("connect: save password: %w", err)
	}
	return path, nil
}

func jsonQuote(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(b)
}
