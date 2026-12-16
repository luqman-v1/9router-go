### fix(tokensaver): keep the Claude identity block first on OAuth nodes

Upstream parity: decolua/9router@2328ec94.

- `InjectSystemPromptClaude` spliced the token-saver prompt at the insertion index derived from the last cached system block; on a single-block Claude Code prompt that index is 0, so the saver prompt became `system[0]` and the identity line moved to `system[1]`, and OAuth-backed Anthropic nodes answered Opus/Sonnet with a bare 429 (Closes #2585).
- When the block at the insertion index starts with the Claude Code identity line, the saver prompt now inserts after it, so the identity stays at `system[0]` with its cache breakpoint. Multi-block prompts, non-Claude formats, string system bodies and OpenAI messages are unchanged.
- Verified red on base with `TestInjectSystemPromptClaudeKeepsIdentityBlockFirst` (identity demoted to `system[1]`) and green on branch; `go test ./internal/tokensaver/`, `gofmt -l internal/tokensaver/` and `go vet ./internal/tokensaver/` clean.