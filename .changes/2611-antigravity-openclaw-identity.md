### fix(antigravity): rewrite the OpenClaw identity to the Antigravity sentence

Upstream parity: decolua/9router@c779db2b.

- The OpenClaw system line is rewritten to `You are a personal assistant running inside Antigravity.` upstream, so the forwarded system text keeps the Antigravity identity; this gateway still rewrote it to the shorter `You are a personal assistant.`.
- One replacement string in `internal/translator/antigravity_prompt_rewrites.go`; the trigger line is unchanged.
- Verified red on base (`TestRewriteAntigravityFingerprints/openclaw_identity`) and green on branch with the translator suite.
