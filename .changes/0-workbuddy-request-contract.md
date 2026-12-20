# Experimental CodeBuddy request contract alignment

Operator-requested experiment on `fix/workbuddy-request-parity`, deliberately
outside the merged-only upstream baseline. References: CodeBuddyIDE 4.12.2 and
installed @tencent-ai/codebuddy-code 2.190.0, dist/codebuddy.js SHA256
f388d9bc8c1b091bf930bb3857eb549f67759668394fe57a9f1aa02ed51cfe91.

Changes:
- CodeBuddy intl (non-ck_): attach X-Model-ID from the request and a fresh trace ID.
- Correct the earlier IDE-derived experiment: CLI 2.190.0 actual model HTTP
  preparation (character offset 10384898) sets X-Request-ID equal to
  X-Conversation-Message-ID, independently of X-Conversation-Request-ID.
- WorkBuddy: enforce stream=true in JSON, not only the Accept header.
- Preserve CN, ck_ and WorkBuddy attribution semantics.

Regression tests exercise header invariants and an httptest HTTP endpoint.
The CLI evidence corrects the previous assumption; this is not full CLI parity.

Deferred: SDK/platform identity changes, account UID propagation, device tokens,
queue/body/reasoning normalization, and agent parent/root metadata. These require
product-specific integration evidence; no credentials or device signals are invented.
The CLI classifies HTTP 403/11140 as risk control rather than ordinary expired auth.
That does not disclose the server's detection logic or prove a request-field cause.

Live unmodified baseline: codebuddy-intl/glm-5.2 returned ok=true, status=200,
blocked=false, latencyMs=3355. No live 11140 reproduction or official-client
capture has been obtained. No claim of ban prevention. No deployment included.
