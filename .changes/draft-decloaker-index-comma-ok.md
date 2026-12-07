### fix(proxy): guard the Claude decloaker's synthetic-event index

- `ClaudeStreamDecloaker.Events` (`internal/proxy/executor/claude_decloak.go`)
  read `event["index"]` with an unchecked `.(float64)` in the synthetic
  `content_block_delta` branch, so a decoy `content_block_start` whose index
  the upstream sent missing, null, or as a string panicked the streaming
  request goroutine with an interface-conversion panic on the Claude
  Messages and cloaked-OpenAI lanes (no recover on that path).
- `index` is now read once with the comma-ok form before the event switch and
  that single value feeds every branch (`content_block_start`,
  `content_block_delta`, `content_block_stop`, and the synthetic delta); a
  missing or malformed index reads as 0, matching how the sibling lines
  already read the same field.
- Regression table (missing, null, string, float, absurd, valid control): the
  missing/null/string rows fail with the original interface-conversion panic
  when the fix is reverted.

Refs #2038