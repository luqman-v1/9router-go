package chat

import (
	"testing"

	"9router/proxy/internal/translator"
)

// TestDeriveUsageEvidence pins the derivation the issue requires: every counter
// carries a source, an explicitly reported zero stays reported, and a counter
// the gateway filled is tagged estimated so a stored row can tell a provider
// count from a gateway guess.
func TestDeriveUsageEvidence(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"a prompt long enough to estimate from"}]}`)
	resp := "a response long enough to estimate the output count from"

	tests := []struct {
		name            string
		usage           translator.OpenAIUsage
		wantInput       usageSource
		wantOutput      usageSource
		wantPrompt      int
		wantCompletion  int
		wantInputEstim  bool
		wantOutputEstim bool
	}{
		{
			name:           "both reported",
			usage:          translator.OpenAIUsage{PromptTokens: 30, CompletionTokens: 10},
			wantInput:      usageReported,
			wantOutput:     usageReported,
			wantPrompt:     30,
			wantCompletion: 10,
		},
		{
			// The defect the issue names: an output-only trailing receipt. The
			// input is missing, so the body estimate fills it, and the row must
			// say so rather than storing the guess as a reported count.
			name:            "output only fills input from the body estimate",
			usage:           translator.OpenAIUsage{CompletionTokens: 12},
			wantInput:       usageEstimated,
			wantOutput:      usageReported,
			wantPrompt:      0,
			wantCompletion:  12,
			wantInputEstim:  true,
			wantOutputEstim: false,
		},
		{
			name:            "input only fills output from the response estimate",
			usage:           translator.OpenAIUsage{PromptTokens: 30},
			wantInput:       usageReported,
			wantOutput:      usageEstimated,
			wantPrompt:      30,
			wantCompletion:  0,
			wantInputEstim:  false,
			wantOutputEstim: true,
		},
		{
			name:            "neither reported estimates both",
			usage:           translator.OpenAIUsage{},
			wantInput:       usageEstimated,
			wantOutput:      usageEstimated,
			wantInputEstim:  true,
			wantOutputEstim: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			usage := tt.usage
			before := usage
			evidence := deriveUsageEvidence(&usage, body, resp)

			if evidence.Input.Source != tt.wantInput {
				t.Errorf("input source = %q, want %q", evidence.Input.Source, tt.wantInput)
			}
			if evidence.Output.Source != tt.wantOutput {
				t.Errorf("output source = %q, want %q", evidence.Output.Source, tt.wantOutput)
			}
			if hasEstimatedUsageEvidence(evidence) != (tt.wantInputEstim || tt.wantOutputEstim) {
				t.Errorf("hasEstimatedUsageEvidence = %v, want %v",
					hasEstimatedUsageEvidence(evidence), tt.wantInputEstim || tt.wantOutputEstim)
			}
			// A reported counter is never touched by the estimate.
			if tt.usage.PromptTokens != 0 && usage.PromptTokens != before.PromptTokens {
				t.Errorf("a reported prompt count was rewritten: %d -> %d", before.PromptTokens, usage.PromptTokens)
			}
			if tt.wantPrompt != 0 && usage.PromptTokens != tt.wantPrompt {
				t.Errorf("prompt = %d, want %d", usage.PromptTokens, tt.wantPrompt)
			}
			if tt.wantCompletion != 0 && usage.CompletionTokens != tt.wantCompletion {
				t.Errorf("completion = %d, want %d", usage.CompletionTokens, tt.wantCompletion)
			}
		})
	}
}

// TestDeriveUsageEvidenceWithNothingToEstimateKeepsZero pins the half of the
// issue's rule this codebase can actually deliver: with no body and no response
// text there is nothing to estimate from, so a zero stays a zero and reads
// unknown — never estimated, and never a fabricated count.
//
// The stronger rule the issue states — "a reported 0 stays reported and is never
// replaced by an estimate" — needs to know the field was PRESENT, and
// translator.OpenAIUsage is a typed struct with no presence information: an
// explicit zero and an omitted field arrive identically. resolveTrailingUsageSummary
// is what carries a reported value forward, because it reads the receipt where the
// provider said the field was there. This test pins what is true without that
// signal, and the gap is recorded here rather than papered over.
func TestDeriveUsageEvidenceWithNothingToEstimateKeepsZero(t *testing.T) {
	usage := translator.OpenAIUsage{PromptTokens: 0, CompletionTokens: 0}
	evidence := deriveUsageEvidence(&usage, nil, "")
	if evidence.Input.Source != usageUnknown {
		t.Errorf("input source = %q, want unknown", evidence.Input.Source)
	}
	if evidence.Output.Source != usageUnknown {
		t.Errorf("output source = %q, want unknown", evidence.Output.Source)
	}
	if usage.PromptTokens != 0 || usage.CompletionTokens != 0 {
		t.Errorf("a zero was estimated over: (%d,%d)", usage.PromptTokens, usage.CompletionTokens)
	}
}

// TestReportedTotalFromReadsOnlyWhatTheReceiptStates pins the other half of the
// total rule: a provider's own total is read from the receipt or not at all, and
// an absent one must not be synthesised.
func TestReportedTotalFromReadsOnlyWhatTheReceiptStates(t *testing.T) {
	if n, ok := reportedTotalFrom(map[string]any{"total_tokens": 120}); !ok || n != 120 {
		t.Errorf("reportedTotalFrom = (%d,%v), want (120,true)", n, ok)
	}
	if n, ok := reportedTotalFrom(map[string]any{"total_tokens": 0}); !ok || n != 0 {
		t.Errorf("an explicit zero total read as (%d,%v), want (0,true)", n, ok)
	}
	if _, ok := reportedTotalFrom(map[string]any{"completion_tokens": 9}); ok {
		t.Error("an absent total_tokens was synthesised")
	}
	if _, ok := reportedTotalFrom(map[string]any{"total_tokens": -5}); ok {
		t.Error("a negative total was read as usable")
	}
}

// TestRepairTrailingInputFillsOnlyWhatIsMissing pins the repair: it may fill a
// missing input count from the request body, and it must not touch a counter the
// provider reported.
func TestRepairTrailingInputFillsOnlyWhatIsMissing(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"a prompt long enough to estimate from"}]}`)

	reported := translator.OpenAIUsage{PromptTokens: 30, CompletionTokens: 10}
	if repairTrailingInput(&reported, body) {
		t.Error("the repair ran on a usage that already reported an input count")
	}
	if reported.PromptTokens != 30 {
		t.Errorf("a reported input count was rewritten: %d", reported.PromptTokens)
	}

	missing := translator.OpenAIUsage{CompletionTokens: 12}
	if !repairTrailingInput(&missing, body) {
		t.Fatal("the repair declined a usage with no input count")
	}
	if missing.PromptTokens <= 0 {
		t.Errorf("the repair did not fill the input count: %d", missing.PromptTokens)
	}
	if missing.CompletionTokens != 12 {
		t.Errorf("the repair touched the reported output count: %d", missing.CompletionTokens)
	}
}

// TestRepairTrailingInputDeclinesWithoutABody pins that a repair with nothing to
// estimate from leaves the row alone rather than inventing a count.
func TestRepairTrailingInputDeclinesWithoutABody(t *testing.T) {
	usage := translator.OpenAIUsage{CompletionTokens: 12}
	if repairTrailingInput(&usage, nil) {
		t.Error("the repair ran without a request body to estimate from")
	}
	if usage.PromptTokens != 0 {
		t.Errorf("the repair invented an input count: %d", usage.PromptTokens)
	}
	if repairTrailingInput(&usage, []byte("{}")) {
		t.Error("the repair ran on a body with no messages to estimate from")
	}
}

// TestResolveTrailingUsageSummaryIsTheMerge pins the rule the issue names: the
// last cumulative receipt is merged without fabricating counters the provider
// omitted, so an output-only receipt keeps the prior reported input count.
func TestResolveTrailingUsageSummaryIsTheMerge(t *testing.T) {
	t.Run("an output only receipt keeps the prior reported input", func(t *testing.T) {
		prior := &translator.OpenAIUsage{PromptTokens: 42, CompletionTokens: 3}
		got := resolveTrailingUsageSummary(map[string]any{
			"completion_tokens": 9,
		}, prior)
		if got == nil {
			t.Fatal("the merge produced nothing")
		}
		if got.PromptTokens != 42 {
			t.Errorf("input = %d, want the prior reported 42", got.PromptTokens)
		}
		if got.CompletionTokens != 9 {
			t.Errorf("output = %d, want 9", got.CompletionTokens)
		}
	})

	t.Run("a receipt reporting both wins", func(t *testing.T) {
		prior := &translator.OpenAIUsage{PromptTokens: 42, CompletionTokens: 3}
		got := resolveTrailingUsageSummary(map[string]any{
			"prompt_tokens":     50,
			"completion_tokens": 11,
		}, prior)
		if got.PromptTokens != 50 || got.CompletionTokens != 11 {
			t.Errorf("got (%d,%d), want (50,11)", got.PromptTokens, got.CompletionTokens)
		}
	})

	t.Run("a nil prior with an output only receipt invents nothing", func(t *testing.T) {
		got := resolveTrailingUsageSummary(map[string]any{
			"completion_tokens": 9,
		}, nil)
		if got == nil {
			t.Fatal("the merge produced nothing")
		}
		if got.PromptTokens != 0 {
			t.Errorf("input = %d, want 0: nothing was reported and there is no prior", got.PromptTokens)
		}
		if got.CompletionTokens != 9 {
			t.Errorf("output = %d, want 9", got.CompletionTokens)
		}
	})

	t.Run("a receipt with no usable counters is not a summary", func(t *testing.T) {
		if got := resolveTrailingUsageSummary(map[string]any{"garbage": true}, nil); got != nil {
			t.Errorf("an unusable receipt produced %+v, want nil", got)
		}
	})
}

// TestResolveTrailingUsageSummaryNeverRewritesAReportedTotal pins the rule the
// issue is named for: a trailing output-only receipt must not rewrite a reported
// total_tokens, even though the derived total would differ.
func TestResolveTrailingUsageSummaryNeverRewritesAReportedTotal(t *testing.T) {
	prior := &translator.OpenAIUsage{PromptTokens: 42, CompletionTokens: 3}
	// The provider reported a total that includes a category the gateway's
	// prompt+completion does not know about (reasoning, here).
	got := resolveTrailingUsageSummary(map[string]any{
		"completion_tokens": 9,
		"total_tokens":      120,
	}, prior)
	if got == nil {
		t.Fatal("the merge produced nothing")
	}
	if got.CompletionTokens != 9 {
		t.Errorf("output = %d, want 9", got.CompletionTokens)
	}
	if got.PromptTokens != 42 {
		t.Errorf("input = %d, want the prior reported 42", got.PromptTokens)
	}
}
