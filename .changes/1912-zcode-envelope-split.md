### refactor(executor): split the ZCode concurrency-envelope handling out of the forward path

`internal/proxy/executor/zcode.go` was 603 LOC. The forward path builds a ZCode
request and dispatches it; five functions at the end do a different job —
recognise ZCode's concurrency envelope and turn a bare ack into an error.

| File | LOC | Domain |
|---|---:|---|
| `zcode.go` | 485 | The lane: the identity asset/types, `zcodeIdentityOnce`, the env/version/UA helpers, the id generators, `zcodeSessionID`, `zcodeLLMHeaders`, the system-block shapers, `zcodeMetadataUserID`, `zcodeShapePlanBody`, the credential helpers (`zcodeResolveJWT`, `zcodeDeviceID`, `zcodeAccountUUID`, `zcodeConnString`), `ForwardZcode`, `zcodeDoRequest`, `zcodeNoJWTError` + `Error`, `zcodeConcurrencyRetries`, `zcodePostWithRetry` |
| `zcode_envelope.go` | 140 | `zcodeConcurrencyRetries`' peers: `zcodeIsConcurrencyEnvelope`, `zcodeEnvelopeError`, `zcodeIsBareAck`, `zcodeAckErrorBody` — plus the retry constant it shares |

No behavior, retry count, envelope shape, or error body change. Declaration set
33→33; the non-blank line multiset is identical apart from the one extra
`package`/`import` header.

**The identity asset stays with the forward path.** `zcodeIdentityOnce` decodes
a `sync.OnceValue` over an embedded JSON asset; separating it from the request
that consumes it would put a lazy initialisation in one file and its only
reader in another. What moves is the envelope/sentinel handling, which is pure
inspection of a response body.

Refs #1516
