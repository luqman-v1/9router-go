package dashboard

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestProviderSupportsModelListing pins the predicate against the branch
// chain in writeConnectionModels. The dashboard's "Check Latest Models" and
// "Import from /models" actions render only for providers in the catalog's
// canListModels set, which this predicate builds — a provider missing from
// the predicate loses its buttons even though the backend can serve it, which
// is exactly the drift this replaces (the hand-copied frontend lists hid the
// buttons for github, codebuddy-cn/intl, free-pi, nous, hcnsec, workbuddy,
// minimax and commandcode-goat).
func TestProviderSupportsModelListing(t *testing.T) {
	listable := []string{
		// Special-branch providers, branch for branch from writeConnectionModels.
		"antigravity", "gemini-cli", "workbuddy", "zed", "claude", "anthropic",
		"qoder", "qoder-cn", "qoder-team", "minimax", "free-pi",
		// Cline / CodeBuddy / GitHub families, including their alias spellings.
		"cline", "cl", "clinepass", "cline-pass", "cp",
		"codebuddy-cn", "codebuddy-intl", "cbcn", "cbai",
		"github",
		// modelsListURL aggregators.
		"tokenharbor", "dahl", "atria", "agnes", "bai", "muse",
		"sumopod", "helbi", "nous", "commandcode", "commandcode-goat", "cmc-goat",
		"vercel-ai-gateway", "chutes", "nvidia", "ollama", "openrouter", "hcnsec",
		// Compatible nodes.
		"openai-compatible-acme", "anthropic-compatible-acme",
	}
	for _, id := range listable {
		if !providerSupportsModelListing(id) {
			t.Errorf("providerSupportsModelListing(%q) = false, want true", id)
		}
	}
	unlistable := []string{
		"deepseek", "openai", "minimax-code", "minimax-code-global", "kimi-coding",
		"deeprelay", "azure", "gitlab", "mistral", "", "openai-compatible",
		"anthropic-compat", "openai-compatiblee-",
	}
	for _, id := range unlistable {
		if providerSupportsModelListing(id) {
			t.Errorf("providerSupportsModelListing(%q) = true, want false", id)
		}
	}
}

// TestHandleGetProviderCatalog_CanListModels proves the catalog serves the
// set the dashboard gates on. It names no new frontend symbol, so the same
// test compiles on the pre-fix tree and fails there on the missing field —
// the behavioral red for this change.
func TestHandleGetProviderCatalog_CanListModels(t *testing.T) {
	h := &DashboardHandler{}
	r := httptest.NewRequest(http.MethodGet, "/api/providers/catalog", nil)
	rec := httptest.NewRecorder()
	h.HandleGetProviderCatalog(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		CanListModels []string `json:"canListModels"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	set := make(map[string]bool, len(payload.CanListModels))
	for _, id := range payload.CanListModels {
		set[id] = true
	}
	// Providers the drifted frontend lists missed while the backend served them.
	for _, id := range []string{"nous", "github", "codebuddy-cn", "free-pi", "hcnsec", "commandcode-goat", "minimax", "workbuddy"} {
		if !set[id] {
			t.Errorf("canListModels missing %q", id)
		}
	}
	// Providers the backend refuses to list must not gain the buttons.
	for _, id := range []string{"deepseek", "kimi-coding", "deeprelay"} {
		if set[id] {
			t.Errorf("canListModels must not contain %q", id)
		}
	}
}
