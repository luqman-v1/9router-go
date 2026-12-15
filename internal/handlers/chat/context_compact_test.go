package chat

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	stdlog "log"
	"os"
	"strings"
	"testing"
)

// compactStageWindow is the context window the deepseek/gpt-3.5-turbo catalogue
// entry publishes (16385). The stage only acts above 85% of it, so the body
// below has to be big enough to cross that line — that coupling is the point:
// a model whose window the catalogue does not size never compacts.
const compactStageWindow = 16385

// compactStageBody builds a conversation that outgrows the serving model's
// budget: two large tool outputs sit behind the protected tail, so only the
// older one is eligible for the fold.
func compactStageBody(t *testing.T) []byte {
	t.Helper()
	var sb strings.Builder
	for i := range 900 {
		sb.WriteString("diagnostic line from the old build log, padded to be a real payload\n")
		_ = i
	}
	big := sb.String()
	body, err := json.Marshal(map[string]any{
		"model": "gpt-3.5-turbo",
		"messages": []any{
			map[string]any{"role": "user", "content": "run the build twice and compare"},
			map[string]any{"role": "assistant", "tool_calls": []any{
				map[string]any{"id": "c1", "type": "function", "function": map[string]any{
					"name": "bash", "arguments": `{"command":"make build"}`,
				}},
			}},
			map[string]any{"role": "tool", "tool_call_id": "c1", "name": "bash", "content": big},
			map[string]any{"role": "assistant", "tool_calls": []any{
				map[string]any{"id": "c2", "type": "function", "function": map[string]any{
					"name": "bash", "arguments": `{"command":"make build"}`,
				}},
			}},
			map[string]any{"role": "tool", "tool_call_id": "c2", "name": "bash", "content": big},
			map[string]any{"role": "user", "content": "compare the two runs"},
		},
	})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	// 0.85 is DefaultContextBudgetRatio; a variable, not a literal, so the
	// conversion is a runtime truncation rather than a constant one.
	ratio := 0.85
	if len(body) <= int(float64(compactStageWindow)*ratio)*4 {
		t.Fatalf("test body is %d bytes, too small to cross the compaction threshold", len(body))
	}
	return body
}

// TestApplyTokenSavers_CompactFoldsAgedToolOutput drives the stage that
// #1058 shipped without a switch: with the saver on and the request over the
// model's budget, the aged tool output reaches the upstream as a head/tail
// stub, the protected tail stays byte-for-byte, and the saving is booked on
// the same scale as RTK's.
func TestApplyTokenSavers_CompactFoldsAgedToolOutput(t *testing.T) {
	h, cleanup := setupHandlerForForward(t)
	defer cleanup()
	h.TokenSaver.SetRTK(false)
	h.TokenSaver.SetCompact(true)

	var logBuf bytes.Buffer
	stdlog.SetOutput(&logBuf)
	defer stdlog.SetOutput(os.Stderr)

	body := compactStageBody(t)
	got, origTokens, savedTokens, savedPct, _ := h.applyTokenSavers(context.Background(), body, false, "deepseek", "gpt-3.5-turbo", "")
	if string(got) == string(body) {
		t.Fatal("expected compaction to rewrite the body")
	}
	if !strings.Contains(string(got), "output compacted") {
		t.Fatalf("the aged tool output was not folded: %.200s", got)
	}
	if strings.Count(string(got), "output compacted") != 1 {
		t.Fatalf("expected exactly one folded output, got %d", strings.Count(string(got), "output compacted"))
	}
	if origTokens <= 0 || savedTokens <= 0 {
		t.Fatalf("expected positive token accounting, got orig=%d saved=%d", origTokens, savedTokens)
	}
	if savedPct <= 0 || savedPct > 100 {
		t.Fatalf("saved pct = %d, want a percentage in (0, 100]", savedPct)
	}
	if !strings.Contains(logBuf.String(), "[token_saver] compact aged old tool output") {
		t.Errorf("expected the compaction log line, got: %s", logBuf.String())
	}
}

// TestApplyTokenSavers_CompactOffLeavesHistoryIntact pins the default the
// other way: with the saver off, an over-budget conversation is forwarded
// untouched. On a tree where the stage is dead code the ON case above cannot
// pass — there is no reachable switch — so this pair is the before/after.
func TestApplyTokenSavers_CompactOffLeavesHistoryIntact(t *testing.T) {
	h, cleanup := setupHandlerForForward(t)
	defer cleanup()
	h.TokenSaver.SetRTK(false)

	body := compactStageBody(t)
	got, orig, saved, pct, _ := h.applyTokenSavers(context.Background(), body, false, "deepseek", "gpt-3.5-turbo", "")
	if string(got) != string(body) {
		t.Fatalf("compaction must be off by default; the body was rewritten: %.120s", got)
	}
	if orig != 0 || saved != 0 || pct != 0 {
		t.Fatalf("expected zero token metrics with the saver off, got orig=%d saved=%d pct=%d", orig, saved, pct)
	}
}

// TestApplyTokenSavers_CompactUnknownWindowIsNoop proves the guard that keeps
// the saver safe on models the catalogue does not size: an unresolved window
// resolves to no budget, and the body is forwarded as the client sent it even
// with the switch on.
func TestApplyTokenSavers_CompactUnknownWindowIsNoop(t *testing.T) {
	h, cleanup := setupHandlerForForward(t)
	defer cleanup()
	h.TokenSaver.SetRTK(false)
	h.TokenSaver.SetCompact(true)

	body := compactStageBody(t)
	got, orig, saved, pct, _ := h.applyTokenSavers(context.Background(), body, false, "", "", "")
	if string(got) != string(body) {
		t.Fatalf("an unknown window must not compact anything; the body was rewritten: %.120s", got)
	}
	if orig != 0 || saved != 0 || pct != 0 {
		t.Fatalf("expected zero token metrics for an unsized model, got orig=%d saved=%d pct=%d", orig, saved, pct)
	}
}
