package translator

import (
	json "encoding/json/v2"
	"strings"
	"testing"
)

// issue #2688: the usage the gateway writes back carries the per-request
// cost, priced by the same internal/pricing pair the ledger records.

const costStreamUsage = `"usage":{"prompt_tokens":1000,"completion_tokens":2000}`

// seedStreamAndTranslate drives one usage-carrying finish chunk through the
// translated lane with the pricing pair seeded, and returns the terminal
// message_delta's usage member.
func seedStreamAndTranslate(t *testing.T, provider, model string) map[string]any {
	t.Helper()
	key := NewSessionKey("cost-test")
	t.Cleanup(func() { ClearStreamState(key) })
	SeedStreamPricing(key, provider, model)
	chunk := []byte(`{"id":"c1","model":"` + model + `","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],` + costStreamUsage + `}`)
	out, err := TranslateOpenAIToClaudeStreamSession(key, chunk)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		payload, ok := strings.CutPrefix(line, "data: ")
		if !ok || !strings.Contains(payload, `"message_delta"`) {
			continue
		}
		var ev struct {
			Usage map[string]any `json:"usage"`
		}
		if json.Unmarshal([]byte(payload), &ev) != nil || ev.Usage == nil {
			t.Fatalf("message_delta without usage: %s", payload)
		}
		return ev.Usage
	}
	t.Fatalf("no message_delta in terminal events:\n%s", out)
	return nil
}

func TestStreamTerminalUsageCarriesCost(t *testing.T) {
	usage := seedStreamAndTranslate(t, "openai", "gpt-4o")
	if got, ok := usage["cost"].(float64); !ok || got <= 0 {
		t.Errorf("terminal usage carries no cost, got %v (%T)", usage["cost"], usage["cost"])
	}
	details, ok := usage["cost_details"].(map[string]any)
	if !ok {
		t.Fatalf("terminal usage carries no cost_details, got %v", usage["cost_details"])
	}
	if v, ok := details["upstream_inference_prompt_cost"].(float64); !ok || v <= 0 {
		t.Errorf("cost_details lacks the input side, got %v", details)
	}
	if v, ok := details["upstream_inference_completions_cost"].(float64); !ok || v <= 0 {
		t.Errorf("cost_details lacks the output side, got %v", details)
	}
}

// A model the tables do not price leaves cost off the wire entirely: an
// invented zero is worse than an absent field.
func TestStreamTerminalUnpricedModelOmitsCost(t *testing.T) {
	usage := seedStreamAndTranslate(t, "openai", "no-such-priced-model")
	if _, ok := usage["cost"]; ok {
		t.Errorf("unpriced model must not render cost, got %v", usage["cost"])
	}
	if _, ok := usage["cost_details"]; ok {
		t.Errorf("unpriced model must not render cost_details")
	}
}

func TestNonStreamUsageCarriesCost(t *testing.T) {
	body := []byte(`{"id":"r1","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":2000}}`)
	out, usage, err := TranslateOpenAIToClaude(body, PricingSeed{Provider: "openai", Model: "gpt-4o"})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	if usage == nil || usage.Cost <= 0 || usage.CostDetails == nil {
		t.Fatalf("returned usage carries no cost: %+v", usage)
	}
	var rendered struct {
		Usage struct {
			Cost        float64           `json:"cost"`
			CostDetails *UsageCostDetails `json:"cost_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(out, &rendered); err != nil {
		t.Fatalf("rendered body: %v\n%s", err, out)
	}
	if rendered.Usage.Cost != usage.Cost {
		t.Errorf("rendered cost %v != stamped %v", rendered.Usage.Cost, usage.Cost)
	}
	if rendered.Usage.CostDetails == nil ||
		rendered.Usage.CostDetails.UpstreamInferencePromptCost <= 0 ||
		rendered.Usage.CostDetails.UpstreamInferenceCompletionsCost <= 0 {
		t.Errorf("rendered cost_details incomplete: %+v", rendered.Usage.CostDetails)
	}
}

// The zero seed (no pricing pair known) leaves the wire shape unchanged — the
// contract callers without a seed relied on.
func TestNonStreamZeroSeedOmitsCost(t *testing.T) {
	body := []byte(`{"id":"r1","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":2000}}`)
	out, usage, err := TranslateOpenAIToClaude(body, PricingSeed{})
	if err != nil || usage == nil {
		t.Fatalf("translate: %v", err)
	}
	if usage.Cost != 0 || usage.CostDetails != nil {
		t.Errorf("zero seed must not stamp a cost, got %v", usage.Cost)
	}
	if strings.Contains(string(out), `"cost"`) {
		t.Errorf("zero seed must not render cost:\n%s", out)
	}
}
