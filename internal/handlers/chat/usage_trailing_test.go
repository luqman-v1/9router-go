package chat

import (
	json "encoding/json/v2"
	"testing"

	"9router/proxy/internal/translator"
)

// TestUsableTokenCounter pins the reported-vs-missing distinction: a zero is a
// usable count, while a negative or non-finite number is not a count at all.
func TestUsableTokenCounter(t *testing.T) {
	tests := []struct {
		name string
		in   any
		want int
		ok   bool
	}{
		{"reported zero", 0, 0, true},
		{"reported count", 42, 42, true},
		{"float count", float64(7), 7, true},
		{"negative is not a count", -1, 0, false},
		{"negative float is not a count", float64(-0.5), 0, false},
		{"string count", "13", 13, true},
		{"blank string is not a count", "  ", 0, false},
		{"garbage string is not a count", "abc", 0, false},
		{"nil is not a count", nil, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := usableTokenCounter(tt.in)
			if ok != tt.ok || got != tt.want {
				t.Fatalf("usableTokenCounter(%v) = (%d,%v), want (%d,%v)", tt.in, got, ok, tt.want, tt.ok)
			}
		})
	}
}

// TestDeriveUsageEvidenceReportedZero pins that an explicit zero stays a
// reported count: a provider that said "0" must never read as unknown, or a
// later estimate would overwrite a genuine value.
func TestDeriveUsageEvidenceReportedZero(t *testing.T) {
	e := deriveUsageEvidence(map[string]any{"prompt_tokens": 0, "completion_tokens": 0})
	if e.Input.Source != usageReported || e.Output.Source != usageReported {
		t.Fatalf("explicit zero must stay reported, got %+v", e)
	}
}

func TestDeriveUsageEvidenceMissingIsUnknown(t *testing.T) {
	e := deriveUsageEvidence(map[string]any{})
	if e.Input.Source != usageUnknown || e.Output.Source != usageUnknown {
		t.Fatalf("absent counters must be unknown, got %+v", e)
	}
}

// TestRepairTrailingInputKeepsReportedTotal pins the accounting rule: an
// estimate fills a missing prompt count but never rewrites a total the provider
// reported, because that total may include categories the estimate omits.
func TestRepairTrailingInputKeepsReportedTotal(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"hello world, this is a long enough prompt to estimate"}]}`)
	summary := map[string]any{"completion_tokens": 12, "total_tokens": 500}
	repairTrailingInput(summary, body)
	if got, _ := tokenCounter(summary["prompt_tokens"]); got <= 0 {
		t.Fatalf("prompt_tokens must be repaired from the body, got %v", summary["prompt_tokens"])
	}
	if got, _ := tokenCounter(summary["total_tokens"]); got != 500 {
		t.Fatalf("reported total must not be rewritten, got %v", summary["total_tokens"])
	}
	evidence, _ := summary["usage_evidence"].(usageEvidence)
	if evidence.Input.Source != usageEstimated {
		t.Fatalf("repaired input must be tagged estimated, got %+v", evidence.Input)
	}
	if summary["estimated"] != true {
		t.Fatalf("estimated flag must be set on a repaired summary")
	}
}

// TestRepairTrailingInputLeavesReportedPromptAlone pins that a reported prompt
// count — including a reported zero on an output-only receipt that also carries
// an explicit input_tokens — is never replaced by an estimate.
func TestRepairTrailingInputLeavesReportedPromptAlone(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"hello world, this is a long enough prompt to estimate"}]}`)
	summary := map[string]any{"prompt_tokens": 0, "input_tokens": 0, "completion_tokens": 9}
	repairTrailingInput(summary, body)
	if _, ok := summary["estimated"]; ok {
		t.Fatalf("a summary with a reported input count must not be flagged estimated")
	}
	if _, ok := summary["usage_evidence"]; ok {
		t.Fatalf("a summary with a reported input count must not gain evidence")
	}
}

// TestResolveTrailingUsageSummaryKeepsPriorInput pins that an output-only
// cumulative receipt does not erase a reported input count carried by the prior
// snapshot.
func TestResolveTrailingUsageSummaryKeepsPriorInput(t *testing.T) {
	previous := map[string]any{"prompt_tokens": 100, "completion_tokens": 5, "total_tokens": 105}
	summary := map[string]any{"completion_tokens": 20, "total_tokens": 120}
	merged := resolveTrailingUsageSummary(summary, previous, nil)
	if got, _ := tokenCounter(merged["prompt_tokens"]); got != 100 {
		t.Fatalf("prior reported input must survive the merge, got %v", merged["prompt_tokens"])
	}
	evidence, _ := merged["usage_evidence"].(usageEvidence)
	if evidence.Input.Source != usageReported {
		t.Fatalf("merged input must stay reported, got %+v", evidence.Input)
	}
	if _, ok := merged["estimated"]; ok {
		t.Fatalf("a merge of reported snapshots must not be flagged estimated")
	}
}

// TestResolveTrailingUsageSummaryPropagatesEstimate pins that a repaired input
// keeps the estimated marker after the merge, so the stored row is honest about
// which counter was guessed.
func TestResolveTrailingUsageSummaryPropagatesEstimate(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"hello world, this is a long enough prompt to estimate"}]}`)
	previous := map[string]any{"prompt_tokens": 0, "completion_tokens": 0}
	summary := map[string]any{"completion_tokens": 8}
	merged := resolveTrailingUsageSummary(summary, previous, body)
	if merged["estimated"] != true {
		t.Fatalf("estimated flag must survive the merge")
	}
	evidence, _ := merged["usage_evidence"].(usageEvidence)
	if evidence.Input.Source != usageEstimated {
		t.Fatalf("repaired input must stay estimated after merge, got %+v", evidence.Input)
	}
}

// TestUsageEvidenceJSONRoundTrip pins that the stored object is valid JSON that
// reads back as the same evidence, both standalone and joined onto a tokens
// blob the way logUsage stores it.
func TestUsageEvidenceJSONRoundTrip(t *testing.T) {
	e := usageEvidence{
		Input:     usageFieldEvidence{Source: usageEstimated, Method: "body_estimate"},
		Output:    usageFieldEvidence{Source: usageReported},
		CacheRead: usageFieldEvidence{Source: usageUnknown},
	}
	fragment := usageEvidenceJSON(e)
	if fragment == "" {
		t.Fatalf("evidence fragment must not be empty")
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte("{"+fragment+"}"), &decoded); err != nil {
		t.Fatalf("evidence members are not valid JSON: %v (%s)", err, fragment)
	}
	// logUsage joins the comma-free fragments through joinJSONTail.
	var appended map[string]any
	joined := `{"prompt_tokens":5,"completion_tokens":2` + joinJSONTail(cacheCreationSplitJSON(&translator.OpenAIUsage{CacheCreation5mInputTokens: 3}), fragment) + `}`
	if err := json.Unmarshal([]byte(joined), &appended); err != nil {
		t.Fatalf("evidence does not join a stored tokens blob: %v (%s)", err, joined)
	}
	if _, ok := appended["usage_evidence"]; !ok {
		t.Fatalf("joined blob lost the evidence: %v", appended)
	}
	if _, ok := appended["cache_creation_5m_input_tokens"]; !ok {
		t.Fatalf("joined blob lost the cache split: %v", appended)
	}
	back := readUsageEvidence(decoded)
	if back == nil {
		t.Fatalf("stored evidence did not read back")
	}
	if back.Input.Source != usageEstimated || back.Input.Method != "body_estimate" {
		t.Fatalf("input evidence did not round-trip: %+v", back.Input)
	}
	if decoded["estimated"] != true {
		t.Fatalf("estimated flag must accompany estimated evidence")
	}
}

// TestEstimateUsageEvidence pins the accounting contract: a counter the
// upstream reported keeps its value and stays reported, while a missing counter
// is filled from the body/response and tagged estimated.
func TestEstimateUsageEvidence(t *testing.T) {
	tests := []struct {
		name          string
		usage         *translator.OpenAIUsage
		body          []byte
		resp          string
		wantPrompt    int
		wantCompleted int
		wantInput     usageSource
		wantOutput    usageSource
	}{
		{
			name:          "reported usage stays reported",
			usage:         &translator.OpenAIUsage{PromptTokens: 30, CompletionTokens: 10},
			body:          []byte(`{"messages":[{"role":"user","content":"hello"}]}`),
			wantPrompt:    30,
			wantCompleted: 10,
			wantInput:     usageReported,
			wantOutput:    usageReported,
		},
		{
			name:          "zero prompt with no body stays unknown",
			usage:         &translator.OpenAIUsage{CompletionTokens: 4},
			wantCompleted: 4,
			wantInput:     usageUnknown,
			wantOutput:    usageReported,
		},
		{
			name:          "missing usage is estimated from body and response",
			usage:         &translator.OpenAIUsage{},
			body:          []byte(`{"messages":[{"role":"user","content":"hello"}]}`),
			resp:          "a long enough response text to estimate the output count",
			wantPrompt:    12,
			wantCompleted: 14,
			wantInput:     usageEstimated,
			wantOutput:    usageEstimated,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := estimateUsageEvidence(tt.usage, tt.body, tt.resp)
			if tt.wantPrompt != 0 && tt.usage.PromptTokens != tt.wantPrompt {
				t.Errorf("prompt_tokens = %d, want %d", tt.usage.PromptTokens, tt.wantPrompt)
			}
			if tt.usage.CompletionTokens != tt.wantCompleted {
				t.Errorf("completion_tokens = %d, want %d", tt.usage.CompletionTokens, tt.wantCompleted)
			}
			if e.Input.Source != tt.wantInput {
				t.Errorf("input evidence = %q, want %q", e.Input.Source, tt.wantInput)
			}
			if e.Output.Source != tt.wantOutput {
				t.Errorf("output evidence = %q, want %q", e.Output.Source, tt.wantOutput)
			}
		})
	}
}
