package clientconfig

import (
	"errors"
	"testing"
)

// parseConnectArgs is hand-rolled and reachable only through the exported
// RunConnect, so its edge cases are pinned here rather than left to a caller
// that has to build a whole run to see them (review item 6).
func TestParseConnectArgs(t *testing.T) {
	tests := []struct {
		name    string
		argv    []string
		want    connectArgs
		wantErr error
	}{
		{
			name: "url only",
			argv: []string{"https://gw.example.com"},
			want: connectArgs{url: "https://gw.example.com", tiers: map[string]string{}},
		},
		{
			name: "tools list keeps order and duplicates",
			argv: []string{"--tools", "claude,codex,claude", "https://gw.example.com"},
			want: connectArgs{url: "https://gw.example.com", tools: []string{"claude", "codex", "claude"}, tiers: map[string]string{}},
		},
		{
			name: "equals form is accepted for the tier flags only",
			argv: []string{"--sonnet=cc/x", "https://gw.example.com"},
			want: connectArgs{url: "https://gw.example.com", tiers: map[string]string{"sonnet": "cc/x"}},
		},
		{
			name: "equals form on a value flag is unknown",
			argv: []string{"--tools=claude", "https://gw.example.com"},
			want: connectArgs{tiers: map[string]string{}},
			// The = branch recognises the four tier flags; anything else is
			// refused rather than guessed at.
			wantErr: ErrInvalidURL,
		},
		{
			name:    "missing value",
			argv:    []string{"--tools"},
			want:    connectArgs{tiers: map[string]string{}},
			wantErr: ErrInvalidURL,
		},
		{
			name:    "unknown long option",
			argv:    []string{"--nope", "https://gw.example.com"},
			want:    connectArgs{tiers: map[string]string{}},
			wantErr: ErrInvalidURL,
		},
		{
			name:    "unknown short option",
			argv:    []string{"-x", "https://gw.example.com"},
			want:    connectArgs{tiers: map[string]string{}},
			wantErr: ErrInvalidURL,
		},
		{
			name:    "second positional is refused",
			argv:    []string{"https://a.example.com", "https://b.example.com"},
			want:    connectArgs{url: "https://a.example.com", tiers: map[string]string{}},
			wantErr: ErrInvalidURL,
		},
		{
			name: "double dash ends option parsing, so the rest is not read",
			argv: []string{"--tools", "claude", "--", "https://gw.example.com"},
			want: connectArgs{tools: []string{"claude"}, tiers: map[string]string{}},
		},
		{
			name: "help is accepted, not refused",
			argv: []string{"--help", "https://gw.example.com"},
			want: connectArgs{url: "https://gw.example.com", tiers: map[string]string{}},
		},
		{
			name: "reset and save are flags",
			argv: []string{"--reset", "--save"},
			want: connectArgs{reset: true, save: true, tiers: map[string]string{}},
		},
		{
			name: "dry-run is an Options field, not an arg",
			argv: []string{"--dry-run", "https://gw.example.com"},
			want: connectArgs{url: "https://gw.example.com", tiers: map[string]string{}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseConnectArgs(tt.argv)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseConnectArgs: %v", err)
			}
			if got.url != tt.want.url || got.reset != tt.want.reset || got.save != tt.want.save ||
				got.allowInsecure != tt.want.allowInsecure || got.model != tt.want.model ||
				got.apiKey != tt.want.apiKey || got.keyName != tt.want.keyName {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
			if !equalStrings(got.tools, tt.want.tools) {
				t.Errorf("tools = %v, want %v", got.tools, tt.want.tools)
			}
			if len(got.tiers) != len(tt.want.tiers) {
				t.Fatalf("tiers = %v, want %v", got.tiers, tt.want.tiers)
			}
			for k, v := range tt.want.tiers {
				if got.tiers[k] != v {
					t.Errorf("tiers[%q] = %q, want %q", k, got.tiers[k], v)
				}
			}
		})
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// --dry-run is recorded and --print-env is accepted, not refused: the CLI
// passes the whole argv through, so a library caller that spells them must not
// fail on them.
func TestParseConnectArgsRecordsDryRunAndAcceptsPrintEnv(t *testing.T) {
	got, err := parseConnectArgs([]string{"--dry-run", "--print-env", "https://gw.example.com"})
	if err != nil {
		t.Fatalf("parseConnectArgs: %v", err)
	}
	if !got.dryRun {
		t.Errorf("got %+v, want dryRun set", got)
	}
}

// --dry-run in argv alone must suppress every request, even when the caller
// left ConnectOptions.DryRun false.
func TestConnectDryRunFlagAloneMakesNoRequests(t *testing.T) {
	f := newConnectFixture(t)
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")

	opts := newConnectOptions(t, home)
	report, err := runConnect([]string{f.srv.URL, "--tools", "claude", "--allow-insecure", "--dry-run"}, opts)
	if err != nil {
		t.Fatalf("runConnect: %v", err)
	}
	if got := f.hits(); got != 0 {
		t.Errorf("server saw %d requests, want 0", got)
	}
	if len(report.Plan) == 0 {
		t.Error("dry run reported no plan")
	}
}

// --api-key in argv skips the login exactly like ConnectOptions.APIKey: the
// library takes the credential from whichever of the two the caller spelled.
func TestConnectAPIKeyFromArgvSkipsLogin(t *testing.T) {
	f := newConnectFixture(t)
	f.requireCookie = true
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")

	opts := newConnectOptions(t, home)
	opts.Password = "" // no terminal either: a login would fail the run
	report, err := runConnect([]string{f.srv.URL, "--tools", "codex", "--model", "cc/claude-sonnet-5-5", "--allow-insecure", "--api-key", fixtureAPIKey}, opts)
	if err != nil {
		t.Fatalf("runConnect: %v", err)
	}
	if len(report.Configured) != 1 || report.Configured[0].ID != "codex" {
		t.Errorf("Configured = %v, want [codex]", report.Configured)
	}
	if f.loginCount() != 0 {
		t.Errorf("server saw %d logins, want 0", f.loginCount())
	}
}
