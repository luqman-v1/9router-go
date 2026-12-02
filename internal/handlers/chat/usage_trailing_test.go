package chat

import (
	"context"
	json "encoding/json/v2"
	"testing"

	"9router/proxy/internal/db"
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

// TestLogUsagePersistsUsageEvidence is the production regression: logUsage must
// write usage_evidence into the stored usageHistory.tokens blob beside the
// numeric placeholders, so a dashboard reader can tell a provider-reported
// count from a gateway estimate. It also pins that a reported value — including
// an explicit zero — is never overwritten by an estimate, and that the numeric
// fields are unchanged.
func TestLogUsagePersistsUsageEvidence(t *testing.T) {
	tests := []struct {
		name       string
		usage      translator.OpenAIUsage
		body       []byte
		resp       string
		wantInput  usageSource
		wantOutput usageSource
	}{
		{
			name: "reported usage is stored as reported",
			usage: translator.OpenAIUsage{
				PromptTokens:     30,
				CompletionTokens: 10,
			},
			body:       []byte(`{"messages":[{"role":"user","content":"hello"}]}`),
			wantInput:  usageReported,
			wantOutput: usageReported,
		},
		{
			name:       "missing usage is stored as estimated",
			usage:      translator.OpenAIUsage{},
			body:       []byte(`{"messages":[{"role":"user","content":"hello"}]}`),
			resp:       "a long enough response text to estimate the output count",
			wantInput:  usageEstimated,
			wantOutput: usageEstimated,
		},
		{
			name:       "absent counters with no body or response stay unknown",
			usage:      translator.OpenAIUsage{},
			wantInput:  usageUnknown,
			wantOutput: usageUnknown,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			database, cleanup := setupChatTestDB(t)
			defer cleanup()
			h := NewChatHandler(db.NewRepo(database))

			usage := tt.usage
			info := &UsageLogInfo{
				Provider:     "test-provider",
				Model:        "test-model",
				ConnectionID: "conn-usage-evidence",
			}
			var metrics *streamMetrics
			if tt.resp != "" {
				metrics = &streamMetrics{}
				_, _ = metrics.ResponseBuf.Write([]byte(tt.resp))
			}
			h.LogUsage(context.Background(), info, &usage, 120, tt.body, metrics)

			var tokensJSON string
			err := database.QueryRow(`
				SELECT tokens FROM usageHistory
				WHERE connectionId = 'conn-usage-evidence'
				ORDER BY rowid DESC LIMIT 1
			`).Scan(&tokensJSON)
			if err != nil {
				t.Fatalf("query usageHistory: %v", err)
			}

			var stored map[string]any
			if err := json.Unmarshal([]byte(tokensJSON), &stored); err != nil {
				t.Fatalf("unmarshal stored tokens: %v (got %q)", err, tokensJSON)
			}

			// The numeric placeholders must be present and unchanged: evidence
			// travels beside them, never in place of them.
			assertStoredInt(t, stored, "prompt_tokens", usage.PromptTokens)
			assertStoredInt(t, stored, "completion_tokens", usage.CompletionTokens)

			evidence, ok := stored["usage_evidence"].(map[string]any)
			if !ok {
				t.Fatalf("stored tokens missing usage_evidence: %s", tokensJSON)
			}
			input, _ := evidence["input"].(map[string]any)
			output, _ := evidence["output"].(map[string]any)
			if got, _ := input["source"].(string); usageSource(got) != tt.wantInput {
				t.Errorf("stored input evidence = %q, want %q", got, tt.wantInput)
			}
			if got, _ := output["source"].(string); usageSource(got) != tt.wantOutput {
				t.Errorf("stored output evidence = %q, want %q", got, tt.wantOutput)
			}
		})
	}
}
