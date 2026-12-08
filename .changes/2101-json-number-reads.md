### Fixed

- Every `.(float64)` read of an upstream-shaped value in `internal/proxy/**`
  silently dropped the integer spelling: this harness's `encoding/json/v2`
  decodes an integer JSON number as `int`/`int64`, so a comma-ok float64 read
  answered `(0, false)` for values the upstream is free to send as `1` instead
  of `1.0` — identical wire bytes either way. `output_index`, token counts,
  `statusCode` and quota figures were the affected shapes, so a Codex tool call
  could go out without its OpenAI index and a usage row could record zero.
  One shared `jsonNumber` helper reads all three numeric spellings and every
  read in the tree now goes through it.

Refs #2101

