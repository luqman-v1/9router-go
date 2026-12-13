package dashboard

import (
	"net/http"
	"testing"
)

// The natural way to declare caps for a catalog model is to register a custom
// model under the id the catalog already owns — the operator's "my gpt-4o does
// reason". The catalog answers reasoning=false for that id; the declaration
// must refine the served entry. It used to be dropped outright because the id
// was taken, so a declared cap never reached the dashboard.
func TestHandleGetModelCaps_DeclaredCapsRefineCollidingID(t *testing.T) {
	repo := setupTestRepoForCaps(t)
	if err := repo.SetKV("customModels", "openai|gpt-4o|llm",
		`{"providerAlias":"openai","id":"gpt-4o","type":"llm","caps":{"reasoning":true,"search":true}}`); err != nil {
		t.Fatalf("seed custom model: %v", err)
	}
	code, caps := fetchCapsWithRepo(t, repo, "openai")
	if code != http.StatusOK {
		t.Fatalf("expected 200, got %d", code)
	}
	got, ok := caps["gpt-4o"]
	if !ok {
		t.Fatalf("gpt-4o missing from caps: %v", caps)
	}
	if !got.Reasoning {
		t.Errorf("gpt-4o Reasoning = false, want true — the declared cap was dropped")
	}
	// Additive means the catalog's own trues survive the merge.
	if !got.Vision {
		t.Errorf("gpt-4o Vision = false, want true — the merge dropped the catalog's cap")
	}
}
