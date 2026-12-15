package tokensaver

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRTKCategoryCountsAddMerge(t *testing.T) {
	var c RTKCategoryCounts
	c.Add("git", 40)
	c.Add("git", 20)
	c.Add("test", 10)
	if c["git"].Count != 2 || c["git"].TokensSaved != 60 || c["git"].CompressedOutputs != 2 {
		t.Errorf("git = %+v, want count=2 tokensSaved=60 outputs=2", c["git"])
	}
	var other RTKCategoryCounts
	other.Add("git", 5)
	other.Add("build", 7)
	c.Merge(other)
	if c["git"].TokensSaved != 65 || c["git"].CompressedOutputs != 3 {
		t.Errorf("git after merge = %+v, want tokensSaved=65 outputs=3", c["git"])
	}
	if c["build"].Count != 1 {
		t.Errorf("build after merge = %+v, want count=1", c["build"])
	}
}

// CompressMessagesWithConfig must hand back the per-filter breakdown of what it
// compressed, so the savings outlive the console log.
func TestCompressMessagesWithConfig_PerFilterStats(t *testing.T) {
	cfg := DefaultRTKConfig()
	content := "  main\n* feature/rtk\n  release\n" + strings.Repeat("noise line\n", 200)

	body, err := json.Marshal(map[string]any{
		"messages": []any{
			map[string]any{
				"role": "assistant",
				"tool_calls": []any{
					map[string]any{
						"id":   "call_1",
						"type": "function",
						"function": map[string]any{
							"name":      "bash",
							"arguments": `{"command":"git branch"}`,
						},
					},
				},
			},
			map[string]any{
				"role":         "tool",
				"tool_call_id": "call_1",
				"content":      content,
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var stats RTKCategoryCounts
	out, ok := CompressMessagesWithConfig(body, cfg, &stats)
	if !ok {
		t.Fatalf("expected compression to apply, body=%s", out)
	}
	entry, ok := stats["git-branch"]
	if !ok {
		t.Fatalf("expected a git-branch filter entry, got %+v", stats)
	}
	if entry.Count != 1 || entry.CompressedOutputs != 1 || entry.TokensSaved <= 0 {
		t.Errorf("git-branch = %+v, want one output with positive savings", entry)
	}

	// No sink: the same call still compresses, and no stats are produced.
	out2, ok2 := CompressMessagesWithConfig(body, cfg)
	if !ok2 {
		t.Error("expected the sink-less call to still compress")
	}
	if string(out2) != string(out) {
		t.Error("the sink must not change the compressed body")
	}
}
