package db

import (
	"strings"
	"testing"
)

// TestUsageByRunTagReturnsExactlyTheTaggedRows pins the #2712 read: the
// per-request ledger rows carrying the client's run tag
// (x-omniroute-session-id) come back newest first with the per-call token
// splits and cost, exact-matched — no wildcard, and untagged rows never join
// another run's answer.
func TestUsageByRunTagReturnsExactlyTheTaggedRows(t *testing.T) {
	repo := newUsageBundleRepo(t)

	tokens := `{"prompt_tokens":100,"completion_tokens":50,"cached_tokens":20,"cache_creation_input_tokens":7,"reasoning_tokens":5}`
	// Insert order = cost-recency order: both run rows share a timestamp
	// second (the bundle stamps its own now), so id DESC is what decides.
	for i, tag := range []string{"lane-1/run-42", "lane-1/run-42", "lane-1/run-43", ""} {
		if err := repo.WriteUsageBundle(UsageBundleWrite{
			Provider: "openai", Model: "gpt-probe-" + string(rune('a'+i)),
			ConnectionID: "conn-1", Endpoint: "/v1/chat/completions",
			PromptTokens: 100, CompletionTkns: 50, Cost: 0.021, Status: "success",
			TokensJSON: tokens, ClientKey: "sk-****wxyz", SessionTag: tag,
		}); err != nil {
			t.Fatalf("bundle %d: %v", i, err)
		}
	}

	rows, err := repo.GetUsageByRunTag("lane-1/run-42")
	if err != nil {
		t.Fatalf("by-run read: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want exactly the two tagged calls", len(rows))
	}
	// Newest first: the second insert is the most recent call of the run.
	if rows[0].Model != "gpt-probe-b" || rows[1].Model != "gpt-probe-a" {
		t.Errorf("order = [%s, %s], want [gpt-probe-b, gpt-probe-a] (newest first)", rows[0].Model, rows[1].Model)
	}
	row := rows[0]
	if row.Provider != "openai" || row.TokensInput != 100 || row.TokensOutput != 50 {
		t.Errorf("row head = %+v", row)
	}
	if row.TokensCacheRead != 20 || row.TokensCacheCreation != 7 || row.TokensReasoning != 5 {
		t.Errorf("token splits = read:%d creation:%d reasoning:%d, want 20/7/5",
			row.TokensCacheRead, row.TokensCacheCreation, row.TokensReasoning)
	}
	if row.AmountUSD != 0.021 {
		t.Errorf("amount_usd = %v, want 0.021", row.AmountUSD)
	}
	if row.RequestID == "" || row.Timestamp == "" {
		t.Errorf("request_id/timestamp must identify the call, got %q / %q", row.RequestID, row.Timestamp)
	}

	// Exact match only: the sibling run's rows answer their own id.
	other, err := repo.GetUsageByRunTag("lane-1/run-43")
	if err != nil {
		t.Fatalf("sibling run read: %v", err)
	}
	if len(other) != 1 || other[0].Model != "gpt-probe-c" {
		t.Errorf("sibling run rows = %+v, want exactly gpt-probe-c", other)
	}

	// An untagged request is nobody's run: an empty query never matches it.
	if empty, err := repo.GetUsageByRunTag(""); err != nil || len(empty) != 0 {
		t.Errorf("empty run tag returned %d rows (err %v), want 0 — untagged rows must not be readable as a run", len(empty), err)
	}
}

// TestUsageByRunUnknownTagIsEmpty covers the miss shape: an unknown run is an
// empty page, not an error.
func TestUsageByRunUnknownTagIsEmpty(t *testing.T) {
	repo := newUsageBundleRepo(t)
	rows, err := repo.GetUsageByRunTag(strings.Repeat("x", 256))
	if err != nil {
		t.Fatalf("by-run read: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("unknown run returned %d rows, want 0", len(rows))
	}
}
