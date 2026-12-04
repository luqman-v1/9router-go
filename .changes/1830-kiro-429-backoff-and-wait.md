### fix(kiro): restore upstream 429 backoff and honour Kiro's stated wait

Kiro 429s were answered with a flat 5s cooldown that never advanced, so the
same throttled account was re-dialled for the rest of the window and the client
saw no `Retry-After`. Two upstream-parity gaps caused it; both are fixed here.

- **Scope free-pi's hourly rule.** `internal/providers/errorclassify.go` had an
  unscoped `rate_limit_exceeded` text rule written for free-pi's hourly cap.
  Upstream `decolua/9router` (`open-sse/config/errorConfig.js`) has no such
  rule, so every provider that carries this code — Kiro's CreateResponse 429
  included — fell into a 5s lock with no growing backoff. The rule is now
  `{Provider: "free-pi", ...}`; every other provider keeps the generic
  `too many requests` exponential backoff (2s → 4s → … → 5m).
- **Honour Kiro's own wait carrier.** Kiro's IDE reads
  `x-amzn-kiro-ratelimit-retry-after` and the body's `retryAfterMilliseconds`;
  kiro-cli's AWS SDK reads `x-amz-retry-after`. All are milliseconds, which
  RFC 9110's seconds parser would read 1000× too large. Those carriers now
  feed `retryAfterWait`, the account cooldown and the combo pass wait, and are
  published to the client as a whole-second `Retry-After` on both `/v1/chat/completions`
  and `/v1/messages`. A standard upstream `Retry-After` still wins verbatim.
  Wire shape sourced from `magpie-community/plugins` `packages/kiro` (`saidWait`,
  community reference for Kiro; upstream decolua has no equivalent).
- **Host rotation on 429 was already correct.** `ForwardKiro` advances to the
  next Amazon surface on any non-200 (including 429) before returning, matching
  upstream `base.shouldRetry`. Added `TestForwardKiro_RotatesOn429BeforeReturning`
  to pin that contract; no production change was needed.

Verified: `go test ./internal/providers/ ./internal/handlers/chat/ ./internal/proxy/`
and `go vet ./internal/providers/ ./internal/handlers/chat/ ./internal/proxy/`.
The scoping test fails on the base tree (kiro 429 returns 5s, level 0) and
passes with the fix (2s growing, level 1+). The carrier test pins the 12.5s
header as a 13s cooldown and client `Retry-After`.
