### Classify OpenCode free-tier errors in combo responses

- Both combo loops now classify terminal OpenCode free-tier refusals as
  `free_tier_quota_exhausted` instead of returning the upstream subscribe prompt.
- The classified retry hint is included in combo retry bookkeeping and reaches
  the client as `Retry-After`.
- Upstream `decolua/9router` `master` commit `989b1eec` (`fix(opencode): retry
  free-lane overload 429 and drop rejected sessions`) drops spent sessions;
  this change is limited to client-facing classification in
  `internal/handlers/chat` and does not claim parity for that behavior.
- Verified with a helper-level regression test using the gate's `FreeUsageLimitError`
  body and a `passRetry.writeError` response assertion; it does not drive combo
  endpoints or an HTTP fake upstream.
