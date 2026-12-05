### refactor(executor): split the Grok web request build from its NDJSON stream reader

`internal/proxy/executor/grok_web.go` was 722 LOC. The package already keeps
the Grok lanes apart (`grok_web_tools*.go`, `grok_web_media.go`,
`grok_web_transport.go`), so this continues that layout:

| File | LOC | Domain |
|---|---:|---|
| `grok_web.go` | 335 | Building the request: the origin/endpoint consts, `grokModelRoute`, `grokModelMap`, `grokResolveModel`, the cookie helpers (`grokStripCookieInputPrefix`, `grokExtractCookieValue`, `grokBuildCookieHeader`), the id generators (`grokRandomHex`, `grokRandomString`, `grokStatsigID`, `grokUUID`, `grokTraceparent`), `grokChatHeaders`, `grokMessagePayload`, `grokDeviceEnvInfo`, `grokChatPayload`, `grokParseMessages` |
| `grok_web_stream.go` | 409 | `grokEventResponse`, `grokChunk`, `grokScanNDJSON`, `ForwardGrokWeb`, `grokStatusFailure`, `grokStreamToClient`, `grokCollectToClient` |

No behavior, header, cookie rule, payload field, or NDJSON frame change.
Declaration set 25→25; the non-blank line multiset is identical apart from the
one extra `package`/`import` header.

The cookie helpers stay with the payload builder: `grokBuildCookieHeader`
decides which cookies are sent, and `grokChatHeaders` is the only caller —
splitting them across files would put the credential shaping away from the
request that carries it.

Refs #1516
