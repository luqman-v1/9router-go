package chat

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	stdlog "log"
	"os"
	"strings"
	"testing"
)

// dedupStageBody builds a request whose two identical large tool results are
// the payload the dedup stage exists for.
func dedupStageBody(t *testing.T) []byte {
	t.Helper()
	var sb strings.Builder
	for i := range 60 {
		fmt.Fprintf(&sb, "build step %d completed with detailed diagnostic output line\n", i)
	}
	content := sb.String()
	body, err := json.Marshal(map[string]any{
		"model": "m",
		"messages": []any{
			map[string]any{"role": "user", "content": "run the build twice"},
			map[string]any{"role": "assistant", "tool_calls": []any{
				map[string]any{"id": "c1", "type": "function", "function": map[string]any{
					"name": "bash", "arguments": `{"command":"make build"}`,
				}},
			}},
			map[string]any{"role": "tool", "tool_call_id": "c1", "name": "bash", "content": content},
			map[string]any{"role": "assistant", "tool_calls": []any{
				map[string]any{"id": "c2", "type": "function", "function": map[string]any{
					"name": "bash", "arguments": `{"command":"make build"}`,
				}},
			}},
			map[string]any{"role": "tool", "tool_call_id": "c2", "name": "bash", "content": content},
		},
	})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	return body
}

// TestApplyTokenSavers_DedupFoldsRepeats drives the public stage: with the
// saver on, the second identical tool result reaches the upstream body as a
// reference, and the saving is booked on the same scale as RTK's.
func TestApplyTokenSavers_DedupFoldsRepeats(t *testing.T) {
	h, cleanup := setupHandlerForForward(t)
	defer cleanup()
	h.TokenSaver.SetDedup(true)

	var logBuf bytes.Buffer
	stdlog.SetOutput(&logBuf)
	defer stdlog.SetOutput(os.Stderr)

	body := dedupStageBody(t)
	got, origTokens, savedTokens, savedPct, _ := h.applyTokenSavers(context.Background(), body, false, "", "", "")
	if string(got) == string(body) {
		t.Fatal("expected dedup to rewrite the body")
	}
	if !strings.Contains(string(got), "duplicate tool output") {
		t.Fatalf("the repeated result was not replaced by a reference: %.200s", got)
	}
	if strings.Count(string(got), "duplicate tool output") != 1 {
		t.Fatalf("expected exactly one stub")
	}
	if origTokens <= 0 || savedTokens <= 0 {
		t.Fatalf("expected positive token accounting, got orig=%d saved=%d", origTokens, savedTokens)
	}
	if savedPct <= 0 || savedPct > 100 {
		t.Fatalf("saved pct = %d, want a percentage in (0, 100]", savedPct)
	}
	if !strings.Contains(logBuf.String(), "[token_saver] dedup folded repeated tool output") {
		t.Errorf("expected the dedup log line, got: %s", logBuf.String())
	}
}

// TestApplyTokenSavers_DedupOffLeavesRepeats pins the default: with the saver
// off, identical tool results are forwarded untouched. On a tree without this
// feature the ON case cannot pass — the stage does not exist — so this pair is
// also the before/after evidence.
func TestApplyTokenSavers_DedupOffLeavesRepeats(t *testing.T) {
	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	body := dedupStageBody(t)
	got, orig, saved, pct, _ := h.applyTokenSavers(context.Background(), body, false, "", "", "")
	if string(got) != string(body) {
		t.Fatalf("dedup must be off by default; the body was rewritten: %.120s", got)
	}
	if orig != 0 || saved != 0 || pct != 0 {
		t.Fatalf("expected zero token metrics with the saver off, got orig=%d saved=%d pct=%d", orig, saved, pct)
	}
}
