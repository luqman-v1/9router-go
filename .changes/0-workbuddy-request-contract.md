# Experimental CodeBuddy intl RE contract alignment

Operator-requested experiment on `fix/workbuddy-request-parity`, deliberately diverging
from the merged-only upstream baseline. Reference: extracted official CodeBuddyIDE
4.12.2 bundle, ensureChatCompletionTraceHeaders and buildModelRequestHeaders.
This is not evidence of the current standalone WorkBuddy or CLI contract.

Changes:
- CodeBuddy intl (non-ck_): send X-Trace-ID and X-Model-ID from the request;
  align X-Request-ID with X-Conversation-Request-ID, retaining an independent message ID.
- WorkBuddy: enforce stream=true in JSON, not only the Accept header.
- Preserve existing CN, ck_ and WorkBuddy attribution semantics. An earlier experimental
  WorkBuddy ID change was reverted because this sample does not justify it.

Tests cover the extracted header invariants and actual HTTP request body at a local
httptest endpoint. No live provider credentials are embedded in fixtures.

Deferred: queue protocol, body/reasoning normalization, desktop device tokens,
IDE-only parent/root metadata, and desktop identity changes. These need active-path
and product-specific evidence before modifying a currently working CLI channel.

Live baseline: deployed unmodified codebuddy-intl/glm-5.2 probe returned
ok=true, status=200, blocked=false, latencyMs=3355. No 11140 reproduction or
live official-client capture is available. No ban-prevention claim is made.
