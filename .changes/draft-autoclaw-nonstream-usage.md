### AutoClaw: record real usage (and cached tokens) on non-stream requests

The AutoClaw upstream is SSE-only, so a `stream:false` request is folded back
into one `chat.completion`. That path wrote the folded body and returned without
publishing the `usage` object the upstream had already sent, so the chat handler
fell back to a body-size estimate: `prompt_tokens` was off by orders of magnitude
and every `cached_tokens` count was recorded as 0.

- Parse the folded body with `translator.ParseResponseUsage` and publish it via
  `translator.SetUsage`, the same call the streaming path makes per chunk. A
  cache-hit turn now records its real prompt and cached-prompt counts instead of
  an estimate.
- Extend the non-stream fold test with `prompt_tokens_details.cached_tokens` and
  assert the captured usage. The assertion fails on the previous code
  (`non-stream usage was not captured`) and passes with the fix.
