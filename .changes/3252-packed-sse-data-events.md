### fix(proxy): split packed SSE data events into separate events
- why: some providers pack two JSON payloads back-to-back with only a single newline between `data:` lines; per SSE that is one event with two joined payloads, so strict clients fail JSON parsing on tool-call streams
- what: the relay inserts a blank separator between adjacent `data:` lines only when both payloads are complete JSON values on their own; multiline JSON events and named-event metadata are left untouched, and lines over `maxSSEHoldback` stream without repair
- how verified: `go test ./internal/proxy -count=1` (719 tests); new regression tests cover packed, already-separated, CRLF, comment, multiline, named-event, oversized-line, and EOF cases
