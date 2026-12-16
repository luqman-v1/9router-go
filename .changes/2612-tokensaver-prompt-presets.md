### feat(tokensaver): custom prompt presets with example conversation pairs

- Upstream parity for decolua/9router@a7a2848f: named custom-prompt presets whose example user/assistant pairs are prepended ahead of the original messages on the Claude messages[], Responses input[] and OpenAI Chat messages[] lanes.
- Storage rides the existing settings mechanism (`systemPromptPresets`: the active preset's name plus presets of name/system/pairs); the active preset's system text becomes the injected prefix, and a legacy prefix edit lands in the active preset so both edit surfaces stay in step.
- Injection fails open: every refusal hands the request body back unchanged. A preset that carries no pairs behaves exactly like the previous single custom prompt.
- Verified with `go test ./internal/tokensaver/ ./internal/handlers/chat/ -count=1` green on the branch and red on a pristine origin/main worktree, plus gofmt and golangci-lint clean.