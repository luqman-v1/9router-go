package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/translator"
)

// The stamped cost rides the usage object the completion path hands to the
// ledger, so the two consumers cannot read different numbers for one request.
func TestForwardRequestStreamUsageObjectCarriesCost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hi\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":2000}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	cfg := &providers.ProviderConfig{BaseURL: srv.URL}
	rec := httptest.NewRecorder()
	body := []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`)
	ctx := translator.WithUsageCapture(context.Background())
	if err := h.forwardRequest(ctx, rec, cfg, "k", body, true, true, nil, nil, "openai", false, false); err != nil {
		t.Fatalf("forwardRequest: %v", err)
	}
	usage := translator.GetAndClearUsage(ctx)
	if usage == nil {
		t.Fatalf("no usage captured")
	}
	if usage.Cost <= 0 {
		t.Errorf("captured usage carries no cost, got %v", usage.Cost)
	}
	if usage.CostDetails == nil {
		t.Errorf("captured usage carries no cost_details")
	}
}
