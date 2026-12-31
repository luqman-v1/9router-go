### fix(autoping): default Codex ping to gpt-6-luna and allow model override
- why: `CodexPingModel` was hardcoded to `gpt-5.6-terra`, which ChatGPT-backed Codex accounts reject with HTTP 400 on every auto-ping tick
- what: switch `CodexPingModel` to `gpt-6-luna` and support an optional `model` override in auto-ping settings (falling back to the provider default when unset)
- how verified: `go test ./internal/schedule/... ./internal/app/...` and `scripts/sanitation-check.sh`
