package clientconfig

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/samber/lo"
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
	// Context is the cancellation scope for every request the run makes. nil
	// means context.Background, so a library caller with no scope still gets a
	// usable default.
	Context context.Context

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
	dryRun        bool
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
		case a == "--help" || a == "-h":
			// The CLI renders the flag table; the library must not refuse it.
			continue
		case a == "--reset":
			out.reset = true
		case a == "--save":
			out.save = true
		case a == "--dry-run":
			// The CLI passes DryRun through ConnectOptions as well; recording it
			// here keeps a library caller that only passes the flag from making
			// requests it asked not to make.
			out.dryRun = true
			continue
		case a == "--print-env":
			// The CLI prints the exports from the same argv; the library only
			// has to not refuse the flag.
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
	ctx := opts.Context
	if ctx == nil {
		ctx = context.Background()
	}

	if err := RejectPasswordFlag(argv); err != nil {
		return ConnectReport{}, err
	}
	args, err := parseConnectArgs(argv)
	if err != nil {
		return ConnectReport{}, err
	}
	dryRun := opts.DryRun || args.dryRun
	if args.url == "" && !args.reset {
		return ConnectReport{}, fmt.Errorf("%w: 9router connect <server-url>", ErrInvalidURL)
	}

	names := args.tools
	if len(names) == 0 {
		names = []string{"claude"}
	}
	adapters, err := ResolveAll(names)
	if err != nil {
		return ConnectReport{}, err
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
		return runConnectReset(adapters, home)
	}

	endpoint, err := ValidateConnectURL(args.url, ConnectURLOptions{
		AllowInsecure: opts.AllowInsecure || args.allowInsecure,
		DryRun:        dryRun,
		AssertPublic:  opts.AssertPublic,
	})
	if err != nil {
		return ConnectReport{}, err
	}
	server := endpoint.URL.String()
	report := ConnectReport{BaseURL: withV1(server)}

	if dryRun {
		report.Plan = connectPlan(adapters, home, server)
		if endpoint.Step8Skipped {
			report.Plan = append(report.Plan, DryRunStep8Notice)
		}
		return report, nil
	}

	client := NewConnectClient(opts.Transport, endpoint, opts.AssertPublic)
	// --api-key is a library input too: a caller that spells it in argv must
	// reach the same "skip the login" path as ConnectOptions.APIKey.
	apiKey, _ := lo.Coalesce(strings.TrimSpace(args.apiKey), strings.TrimSpace(opts.APIKey))
	cookie := ""
	if apiKey == "" {
		cookie, apiKey, report, err = connectLogin(ctx, client, server, args, opts, report)
		if err != nil {
			return report, err
		}
	}
	report.APIKeyDisplay = maskConnectKey(apiKey)

	// The server's own model choices are best-effort: a server that will not
	// answer the dashboard route leaves the tables empty, which is the "keep
	// the client's own default" case.
	serverModels := connectServerModels(ctx, client, server, cookie, adapters)

	shared := serverModels["opencode"]
	// One read for the whole run: claude is the only client with tiers, and the
	// route is the same one connectServerModels already skipped for it.
	claudeTiers := connectClaudeTiers(ctx, client, server, cookie)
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
			ServerTiers: claudeTiers,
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
	if len(report.Skipped) > 0 {
		return report, fmt.Errorf("connect: %d tool(s) skipped: %s", len(report.Skipped), strings.Join(report.Skipped, ", "))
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

// runConnectReset removes what a previous connect wrote. It returns the report
// and prints nothing: the CLI renders every report in one place, so a second
// writer here printed the summary twice.
func runConnectReset(adapters []Adapter, home string) (ConnectReport, error) {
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
	if len(report.Failed) > 0 {
		return report, fmt.Errorf("connect --reset: %d tool(s) failed", len(report.Failed))
	}
	return report, nil
}

// connectPlan renders what a run would write without touching the disk. A
// client whose config directory does not exist yet has nothing to plan.
func connectPlan(adapters []Adapter, home, server string) []string {
	return lo.FlatMap(adapters, func(a Adapter, _ int) []string {
		plans, err := a.Plan(Options{Home: home, BaseURL: server})
		if err != nil {
			return nil
		}
		return lo.FlatMap(plans, func(p FilePlan, _ int) []string {
			return lo.Map(p.Edits, func(e Edit, _ int) string {
				return p.File.Path + ": " + strings.Join(e.KeyPath, ".")
			})
		})
	})
}

// connectLogin runs the dashboard login and returns the session cookie and the
// API key to use. The saved password is written only when --save was given.
