### Chat requests read the settings row and resolve the model once

The chat completions and responses path paid 5 reads of the `settings` row and
2 full `providerNodes` scans per request: the access gate re-resolved the
model after the dispatcher, and the guardrail kill-switch plus per-provider
header overrides each re-read the row on top of the existing request holder.

The request context now carries three memos installed once at the entry
points: the settings row (typed and raw views share one read), the model
resolution keyed by the request's provider-preference bytes, and the
jailbreak doc shared across combo legs. Measured with a counting sqlite driver
around one full `HandleChatCompletions` call: 28 -> 23 SQL statements, 5 -> 1
settings row reads, 2 -> 1 provider-node scans. Regression tests drive the real
handler path and fail on `main` (5 and 2) and pass here (1 and 1). No global
caches — a fresh request always re-reads, so settings changes are never stale.
