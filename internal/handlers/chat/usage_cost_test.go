package chat

import (
	"context"
	json "encoding/json/v2"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/pricing"
	"9router/proxy/internal/providers"
)

// issue #2688: the usage the gateway writes back to the client must carry the
// per-request cost — the same USD estimate the usageHistory row records, from
// internal/pricing — in every shape the gateway itself renders: the terminal
// usage chunk of a translated stream and the usage block of a translated
// non-streaming body. An upstream body relayed untouched is out of scope; the
// gateway only prices what it renders.

type costDetails struct {
	UpstreamInferencePromptCost      float64 `json:"upstream_inference_prompt_cost"`
	UpstreamInferenceCompletionsCost float64 `json:"upstream_inference_completions_cost"`
}

type clientUsage struct {
	Cost        float64      `json:"cost"`
	CostDetails *costDetails `json:"cost_details"`
}

func assertCostMatchesLedgerFormula(t *testing.T, got clientUsage, provider, model string, prompt, completion int) {
	t.Helper()
	want := pricing.EstimateCost(provider, model, pricing.TokenCounts{
		PromptTokens:     prompt,
		CompletionTokens: completion,
	})
	if want == 0 {
		t.Fatalf("test model %s/%s prices to zero; pick one the tables price", provider, model)
	}
	if math.Abs(got.Cost-want) > 1e-12 {
		t.Errorf("usage.cost = %v, want the ledger formula's %v", got.Cost, want)
	}
	if got.CostDetails == nil {
		t.Fatalf("usage.cost_details missing; want the prompt/completions split of %v", want)
	}
	inputWant := float64(prompt) / 1_000_000 * 2.5 // gpt-4o canonical input rate
	outputWant := float64(completion) / 1_000_000 * 10
	if math.Abs(got.CostDetails.UpstreamInferencePromptCost-inputWant) > 1e-12 {
		t.Errorf("cost_details.upstream_inference_prompt_cost = %v, want %v",
			got.CostDetails.UpstreamInferencePromptCost, inputWant)
	}
	if math.Abs(got.CostDetails.UpstreamInferenceCompletionsCost-outputWant) > 1e-12 {
		t.Errorf("cost_details.upstream_inference_completions_cost = %v, want %v",
			got.CostDetails.UpstreamInferenceCompletionsCost, outputWant)
	}
}

// The translated streaming lane: the terminal message_delta usage the gateway
// synthesizes carries cost + cost_details.
func TestForwardRequestClaudeStreamUsageCarriesCost(t *testing.T) {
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
	if err := h.forwardRequest(context.Background(), rec, cfg, "k", body, true, true, nil, nil, "openai", false, false); err != nil {
		t.Fatalf("forwardRequest: %v", err)
	}

	var delta clientUsage
	found := false
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		payload, ok := strings.CutPrefix(line, "data: ")
		if !ok || !strings.Contains(payload, `"message_delta"`) {
			continue
		}
		var ev struct {
			Usage *clientUsage `json:"usage"`
		}
		if json.Unmarshal([]byte(payload), &ev) == nil && ev.Usage != nil {
			delta = *ev.Usage
			found = true
		}
	}
	if !found {
		t.Fatalf("no message_delta usage chunk in response:\n%s", rec.Body.String())
	}
	assertCostMatchesLedgerFormula(t, delta, "openai", "gpt-4o", 1000, 2000)
}

// The translated non-streaming lane: the usage block of the Claude body the
// gateway renders carries cost + cost_details.
func TestForwardRequestClaudeJSONUsageCarriesCost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"r1","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":2000}}`))
	}))
	defer srv.Close()

	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	cfg := &providers.ProviderConfig{BaseURL: srv.URL}
	rec := httptest.NewRecorder()
	body := []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`)
	if err := h.forwardRequest(context.Background(), rec, cfg, "k", body, false, true, nil, nil, "openai", false, false); err != nil {
		t.Fatalf("forwardRequest: %v", err)
	}

	var resp struct {
		Usage *clientUsage `json:"usage"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("response is not a Claude message:\n%s", rec.Body.String())
	}
	if resp.Usage == nil {
		t.Fatalf("response carries no usage:\n%s", rec.Body.String())
	}
	assertCostMatchesLedgerFormula(t, *resp.Usage, "openai", "gpt-4o", 1000, 2000)
}

// A model the pricing tables do not price leaves the cost fields out entirely:
// an invented zero is worse than an absent field.
func TestForwardRequestClaudeStreamUnpricedModelOmitsCost(t *testing.T) {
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
	body := []byte(`{"model":"no-such-priced-model","messages":[{"role":"user","content":"hi"}]}`)
	if err := h.forwardRequest(context.Background(), rec, cfg, "k", body, true, true, nil, nil, "openai", false, false); err != nil {
		t.Fatalf("forwardRequest: %v", err)
	}
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		payload, ok := strings.CutPrefix(line, "data: ")
		if !ok || !strings.Contains(payload, `"message_delta"`) {
			continue
		}
		if strings.Contains(payload, `"cost"`) {
			t.Errorf("unpriced model must not render a cost field:\n%s", payload)
		}
	}
}
