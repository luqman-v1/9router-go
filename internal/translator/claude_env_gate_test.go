package translator

import (
	"bytes"
	json "encoding/json/v2"
	"strings"
	"testing"
)

const openCodeEnvBlock = "Here is some useful information about the environment you are running in:\n<env>\n  Workspace root folder: C:/work\n  Is directory a git repo: no\n</env>"

func TestNeutralizeClaudeOpenCodeEnvBlock(t *testing.T) {
	t.Run("rewrites heading in string system", func(t *testing.T) {
		body := []byte(`{"system":"You are helpful.\n\n` + strings.ReplaceAll(openCodeEnvBlock, "\n", `\n`) + `","messages":[{"role":"user","content":"hi"}]}`)
		out := NeutralizeClaudeOpenCodeEnvBlock(body)
		var req struct {
			System   string `json:"system"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(out, &req); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if strings.Contains(req.System, openCodeEnvGateHeading) {
			t.Errorf("trigger heading survived: %s", req.System)
		}
		if !strings.Contains(req.System, openCodeEnvGateReplacement) {
			t.Errorf("replacement missing: %s", req.System)
		}
		for _, want := range []string{"You are helpful.", "Workspace root folder: C:/work", "Is directory a git repo: no"} {
			if !strings.Contains(req.System, want) {
				t.Errorf("system lost %q: %s", want, req.System)
			}
		}
		if len(req.Messages) != 1 || req.Messages[0].Content != "hi" {
			t.Errorf("messages changed: %+v", req.Messages)
		}
	})

	t.Run("rewrites heading in system text block", func(t *testing.T) {
		body := []byte(`{"system":[{"type":"text","text":"intro"},{"type":"text","text":"` + strings.ReplaceAll(openCodeEnvBlock, "\n", `\n`) + `"}],"messages":[]}`)
		out := NeutralizeClaudeOpenCodeEnvBlock(body)
		if bytes.Contains(out, []byte(openCodeEnvGateHeading)) {
			t.Errorf("trigger heading survived: %s", out)
		}
		if !bytes.Contains(out, []byte(`"text":"intro"`)) || !bytes.Contains(out, []byte(openCodeEnvGateReplacement)) {
			t.Errorf("unexpected output: %s", out)
		}
	})

	t.Run("idempotent", func(t *testing.T) {
		body := []byte(`{"system":"` + strings.ReplaceAll(openCodeEnvBlock, "\n", `\n`) + `","messages":[]}`)
		once := NeutralizeClaudeOpenCodeEnvBlock(body)
		twice := NeutralizeClaudeOpenCodeEnvBlock(once)
		if !bytes.Equal(once, twice) {
			t.Errorf("second pass changed body:\nonce:  %s\ntwice: %s", once, twice)
		}
	})

	t.Run("passthrough without trigger", func(t *testing.T) {
		for _, body := range [][]byte{
			[]byte(`{"system":"plain prompt","messages":[{"role":"user","content":"hi"}]}`),
			[]byte(`{"messages":[{"role":"user","content":"hi"}]}`),
		} {
			if out := NeutralizeClaudeOpenCodeEnvBlock(body); !bytes.Equal(out, body) {
				t.Errorf("body rewritten:\n in: %s\nout: %s", body, out)
			}
		}
	})

	t.Run("fail open on invalid json", func(t *testing.T) {
		body := []byte(`{"system":"` + strings.ReplaceAll(openCodeEnvBlock, "\n", `\n`) + `"`)
		out := NeutralizeClaudeOpenCodeEnvBlock(body)
		if !bytes.Equal(out, body) {
			t.Errorf("invalid body rewritten:\n in: %s\nout: %s", body, out)
		}
	})
}
