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

// TestEstimateUsageEvidence pins the accounting contract: the numeric fill is
// the legacy behavior (a zero counter is estimated from the body/response), a
// filled counter is tagged estimated, a positive counter stays reported, and a
// zero that was not filled is unknown (a typed zero cannot be told from an
// omitted field).
func TestEstimateUsageEvidence(t *testing.T) {
	t.Run("reported usage stays reported", func(t *testing.T) {
		usage := &translator.OpenAIUsage{PromptTokens: 30, CompletionTokens: 10}
		e := estimateUsageEvidence(usage, []byte(`{"messages":[{"role":"user","content":"hello"}]}`), "a long enough response text to estimate the output count")
		if usage.PromptTokens != 30 || usage.CompletionTokens != 10 {
			t.Fatalf("reported counts must not be overwritten: %+v", usage)
		}
		if e.Input.Source != usageReported || e.Output.Source != usageReported {
			t.Fatalf("reported counts must stay reported: %+v", e)
		}
	})

	t.Run("missing usage is estimated from body and response", func(t *testing.T) {
		usage := &translator.OpenAIUsage{}
		e := estimateUsageEvidence(usage, []byte(`{"messages":[{"role":"user","content":"hello"}]}`), "a long enough response text to estimate the output count")
		if usage.PromptTokens != 12 || usage.CompletionTokens != 14 {
			t.Fatalf("numeric estimate changed: %+v", usage)
		}
		if e.Input.Source != usageEstimated || e.Output.Source != usageEstimated {
			t.Fatalf("filled counters must be estimated: %+v", e)
		}
	})

	t.Run("zero with no body or response stays unknown", func(t *testing.T) {
		usage := &translator.OpenAIUsage{}
		e := estimateUsageEvidence(usage, nil, "")
		if usage.PromptTokens != 0 || usage.CompletionTokens != 0 {
			t.Fatalf("nothing to estimate from: %+v", usage)
		}
		if e.Input.Source != usageUnknown || e.Output.Source != usageUnknown {
			t.Fatalf("unfilled zero must be unknown: %+v", e)
		}
	})

	t.Run("absent cache is unknown, positive cache is reported", func(t *testing.T) {
		absent := &translator.OpenAIUsage{PromptTokens: 5, CompletionTokens: 2}
		e := estimateUsageEvidence(absent, nil, "")
		if e.CacheRead.Source != usageUnknown || e.CacheCreation.Source != usageUnknown {
			t.Fatalf("absent cache must be unknown: %+v", e)
		}

		present := &translator.OpenAIUsage{PromptTokens: 5, CompletionTokens: 2, CachedTokens: 4, CacheCreationInputTokens: 3}
		e = estimateUsageEvidence(present, nil, "")
		if e.CacheRead.Source != usageReported || e.CacheCreation.Source != usageReported {
			t.Fatalf("positive cache must be reported: %+v", e)
		}
	})
}

// TestLogUsagePersistsUsageEvidence is the production regression: logUsage must
// write usage_evidence into the stored usageHistory.tokens blob beside the
// numeric placeholders, and the numeric accounting (prompt, completion, total)
// must be identical to the legacy behavior. It pins the persisted policy end to
// end for empty, partial and positive typed receipts:
//   - absent cache fields are unknown, not reported through a zero;
//   - a positive cache count is reported;
//   - a filled counter is estimated, an unfilled zero is unknown;
//   - the numeric values match the base estimate for the same input.
func TestLogUsagePersistsUsageEvidence(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"hello world, this is a long enough prompt to estimate"}]}`)
	resp := "a long enough response text to estimate the output count"

	tests := []struct {
		name       string
		usage      *translator.OpenAIUsage
		body       []byte
		resp       string
		wantInput  usageSource
		wantOutput usageSource
		wantCacheR usageSource
		wantCacheC usageSource
		wantPrompt int
		wantComp   int
	}{
		{
			name:       "reported usage with absent cache",
			usage:      &translator.OpenAIUsage{PromptTokens: 30, CompletionTokens: 10},
			body:       body,
			wantInput:  usageReported,
			wantOutput: usageReported,
			wantCacheR: usageUnknown,
			wantCacheC: usageUnknown,
			wantPrompt: 30,
			wantComp:   10,
		},
		{
			name:       "positive cache is reported",
			usage:      &translator.OpenAIUsage{PromptTokens: 30, CompletionTokens: 10, CachedTokens: 8, CacheCreationInputTokens: 5},
			body:       body,
			wantInput:  usageReported,
			wantOutput: usageReported,
			wantCacheR: usageReported,
			wantCacheC: usageReported,
			wantPrompt: 30,
			wantComp:   10,
		},
		{
			name:       "empty receipt keeps legacy estimates",
			usage:      &translator.OpenAIUsage{},
			body:       body,
			resp:       resp,
			wantInput:  usageEstimated,
			wantOutput: usageEstimated,
			wantCacheR: usageUnknown,
			wantCacheC: usageUnknown,
			wantPrompt: 24,
			wantComp:   14,
		},
		{
			name:       "partial receipt fills only the missing counter",
			usage:      &translator.OpenAIUsage{PromptTokens: 20},
			body:       body,
			resp:       resp,
			wantInput:  usageReported,
			wantOutput: usageEstimated,
			wantCacheR: usageUnknown,
			wantCacheC: usageUnknown,
			wantPrompt: 20,
			wantComp:   14,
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
			h.LogUsage(context.Background(), info, usage, 120, tt.body, metrics)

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

			// Numeric accounting must be identical to the legacy estimate.
			assertStoredInt(t, stored, "prompt_tokens", tt.wantPrompt)
			assertStoredInt(t, stored, "completion_tokens", tt.wantComp)
			assertStoredInt(t, stored, "total_tokens", tt.wantPrompt+tt.wantComp)

			evidence, ok := stored["usage_evidence"].(map[string]any)
			if !ok {
				t.Fatalf("stored tokens missing usage_evidence: %s", tokensJSON)
			}
			assertEvidenceSource(t, evidence, "input", tt.wantInput)
			assertEvidenceSource(t, evidence, "output", tt.wantOutput)
			assertEvidenceSource(t, evidence, "cacheRead", tt.wantCacheR)
			assertEvidenceSource(t, evidence, "cacheCreation", tt.wantCacheC)
		})
	}
}

func assertEvidenceSource(t *testing.T, evidence map[string]any, field string, want usageSource) {
	t.Helper()
	entry, _ := evidence[field].(map[string]any)
	got, _ := entry["source"].(string)
	if usageSource(got) != want {
		t.Errorf("stored %s evidence = %q, want %q", field, got, want)
	}
}
