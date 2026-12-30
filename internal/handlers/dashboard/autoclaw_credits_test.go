package dashboard

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The snapshot is the only read surface for AutoClaw credits, so the endpoint
// is exactly a file server with a parse gate: present and well-formed serves
// the balance; absent, unparseable, or wrongly stamped answers 404, which the
// dashboard renders as no card.
func TestHandleGetAutoClawCreditsServesSnapshot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "autoclaw-credits.json")
	if err := os.WriteFile(path, []byte(`{
	  "total": 1118,
	  "rewardPoints": 1118,
	  "ledger": [{"description":"AutoClaw GLM-5.3-Flash model usage","date":"12/06/2026, 11:12","amount":-1}],
	  "capturedAt": "2026-12-06T03:35:46.000Z",
	  "source": "autoclaw-credits-panel"
	}`), 0o644); err != nil {
		t.Fatalf("write snapshot: %v", err)
	}
	t.Setenv("AUTOCLAW_SNAPSHOT", path)

	h := &DashboardHandler{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/usage/autoclaw-credits", nil)
	h.HandleGetAutoClawCredits(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	body := rec.Body.String()
	for _, want := range []string{`"total":1118`, `GLM-5.3-Flash`, `"rewardPoints":1118`} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %s: %s", want, body)
		}
	}
}

func TestHandleGetAutoClawCreditsMissingFileIs404(t *testing.T) {
	t.Setenv("AUTOCLAW_SNAPSHOT", filepath.Join(t.TempDir(), "nope.json"))
	h := &DashboardHandler{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/usage/autoclaw-credits", nil)
	h.HandleGetAutoClawCredits(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", rec.Code, rec.Body.String())
	}
}
