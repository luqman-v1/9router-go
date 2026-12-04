### refactor(executor): split the Kiro create-response request build from its stream reader

`internal/proxy/executor/kiro_createresponse.go` was 645 LOC. Building the
request and consuming the answer are separate concerns that share only the
header builder:

| File | LOC | Domain |
|---|---:|---|
| `kiro_createresponse.go` | 416 | Building the request: the mode consts, `kiroRuntimeRegions`, `kiroCreateResponseMode`, `kiroCreateResponseEndpoint`, `buildKiroCreateResponseBody`, the two input appenders, `kiroCreateResponseTools`, `kiroCreateResponseReasoning`, `kiroCreateResponseMetadata`, `resolvedCreateResponseModel`, `kiroCreateResponseOrigin`, `kiroCreateResponseProfileArn`, `buildKiroCreateResponseHeaders`, `executeKiroCreateResponse`, `kiroCreateResponseStream` |
| `kiro_createresponse_stream.go` | 246 | Reading the answer: `kiroCRStream` and its methods (`run`, `process`, `emitText`, `startToolCall`, `emitCompletion`, `emitChunk`), plus `kiroCRCallID` and `kiroCRTokenCount` |

No behavior, endpoint, region table, or emitted-frame change. Declaration set
24→24; the non-blank line multiset is identical apart from the one extra
`package`/`import` header.

**`kiroCRStream` moves as one unit with every method.** `process` (83 lines)
writes through `emitText`/`startToolCall`/`emitCompletion`/`emitChunk`, and
those four read the same struct fields the dispatch sets. Splitting the
dispatch from its emitters would leave the reader's state spread across files
while the only place that mutates it sits in another.

`git status` after writing showed exactly one modified file and one new one —
the check that catches a planned name colliding with an existing file.

Refs #1516
