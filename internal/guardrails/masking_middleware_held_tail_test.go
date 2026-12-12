package guardrails

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// maskingHeldTailStore is the one policy capability the masking middleware
// needs, returned in its unexported shape so the test does not need a database.
type maskingHeldTailStore struct{}

func (maskingHeldTailStore) ListGuardrailPolicies(scope, scopeID string) ([]policy, error) {
	return []policy{{Config: `{"detectors":["pii"],"action":"mask"}`}}, nil
}

// TestMaskingMiddlewareReleasesTheHeldTail pins that a masked response is
// complete when the handler returns. Without Close, the writer keeps the last
// bytes forever because `{{not-a-placeholder` looks like an unfinished
// placeholder.
func TestMaskingMiddlewareReleasesTheHeldTail(t *testing.T) {
	const held = "data: value {{not-a-placeholder"
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(held)); err != nil {
			t.Fatalf("write: %v", err)
		}
	})

	mw := Masking(maskingHeldTailStore{}, nil, func(context.Context) bool { return true })(handler)
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"m"}`)))

	if got := rec.Body.String(); !strings.Contains(got, "not-a-placeholder") {
		t.Fatalf("held tail lost: body = %q, want it to contain %q", got, "not-a-placeholder")
	}
	if got := rec.Body.String(); strings.HasSuffix(got, "{{") {
		t.Errorf("a partial placeholder suffix reached the client: %q", got)
	}
}
