### feat(usage): per-request log omission headers (Helicone-compatible)

- `Helicone-Omit-Request: true` / `Helicone-Omit-Response: true` stop one request's prompt/response bodies from being written to the request-detail store while the request is still served normally (#2691).
- Each header omits only its own body: the detail row keeps provider, model, status, tokens, latency and cost, and the omitted body is replaced by `[omitted by request]`, so the payload view explains the gap instead of looking like a bug.
- The headers may only narrow the operator's `ObservabilityMode` — `off` still logs nothing, unrecognised values still log everything — and usage accounting is untouched, so budgets cannot under-count an omitted request.
- Self-host guarantee: request details live in this fork's own SQLite, so the bodies are never written, not deleted from a hosted log store later.
- Verified RED on a pristine `origin/main` worktree (bodies stored despite the headers) and green on the branch, end-to-end through `HandleChatCompletions` against a mock upstream on both the success and failure paths.
