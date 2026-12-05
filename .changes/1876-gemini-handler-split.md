### refactor(chat): split the Gemini lane by forward, OAuth refresh, continuation and stream

`internal/handlers/chat/gemini_handler.go` was 943 LOC covering four
independent concerns. The package already keeps Gemini files apart
(`gemini_v1beta.go`), so this continues that convention:

| File | LOC | Domain |
|---|---:|---|
| `gemini_handler.go` | 268 | `antigravityConnData`, `maxLongDecodeHops`, `forwardGeminiNativeRequest`, `StoreAntigravityProjectID`, `storeAntigravityProjectID` |
| `gemini_handler_oauth.go` | 366 | `oauthTokenResult`, `RefreshOAuthTokenIfExpired`, `ForceRefreshOAuthToken`, `refreshOAuthTokenIfExpired`, `oauthRefreshNeeded`, `refreshOAuthLocked`, `forceRefreshOAuthToken`, `forceRefreshLocked` |
| `gemini_handler_continuation.go` | 156 | `isLongDecodeModel`, `followLongDecodeContinuation`, `buildContinuationRequest` |
| `gemini_handler_stream.go` | 197 | `handleGeminiStream`, `handleGeminiNonStream` |

No behavior, URL, or signature change. Declaration set 18→18.

### Lint on the moved code

Eight `errcheck` findings the baseline hid, all in the stream writers:
`hw.Close`, `hw.Write`, two `metrics.ResponseBuf.Write`, and four `w.Write`.
Fixed with the form already used across this package (`chat.go:202`,
`chat_system_handlers.go:47`): `defer func() { _ = hw.Close() }()` and
`_, _ = w.Write(...)`. A failed write to a client that already disconnected is
not actionable at these sites — the surrounding code already tracks
`totalBytesWritten` for the metrics path — so discarding the result is the
existing contract, not a new one.

Refs #1516
