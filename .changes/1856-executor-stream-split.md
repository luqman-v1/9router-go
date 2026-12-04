### refactor(executor): split the stream handlers by provider family

`internal/proxy/executor/stream.go` carried three independent stream
decoders in one 1809-line file: the Codex Responses→Chat SSE converter, the
Kiro EventStream reader, and the CommandCode NDJSON bridge. Split them along
the domain boundaries the file already marked with section comments:

- `stream.go` (862) — Codex: `CodexStreamState`, `ProcessCodexEvent`,
  `handleCodexStream`, `writeSSEFinish`, and the failure-event helpers.
- `kiro_stream.go` (430) — Kiro: `kiroStreamState`, `handleKiroStream`,
  `handleKiroNonStream`, `sseCollectWriter`, `writeSSE`, `kiroCatalogModel`.
- `commandcode_stream.go` (547) — CommandCode: `CommandcodeStreamState`,
  `ProcessCommandcodeEvent`, `BuildCommandcodeChunk`, `handleCommandcodeStream`,
  `handleCommandcodeNonStream`, the usage and error parsers.

No behavior, signature, or wire-contract change. Function set 28→28, type set
unchanged, and the non-blank line multiset differs only by the two extra
`package`/`import` headers the new files need.

Verified: `go build`, `go vet`, and `go test ./internal/proxy/executor/`
(29.5s) pass.

Refs #1516
