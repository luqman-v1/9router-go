### refactor(media): split the voice catalogue fetchers by platform family

`internal/handlers/media/voices.go` was 809 LOC: the cache and the HTTP
handler, the country/language name tables, and seven per-provider fetchers.
The package already keeps media lanes apart (`uc_web*.go`,
`antigravity_*.go`), so this continues that layout:

| File | LOC | Domain |
|---|---:|---|
| `voices.go` | 275 | Cache + handler: the cache consts, `edgeVoicesURL`, `voiceCacheEntry`, the cache mutex, `countryNames`, `langNames`, `countryName`, `langName`, `HandleAudioVoices`, `connectionAPIKey`, and the two scalar coercers |
| `voices_fetch.go` | 228 | Locally-derivable catalogues: `fetchEdgeTTSVoices`, `fetchElevenLabsVoices`, `geminiPrebuilt`, `fetchGeminiVoices`, `localVoiceLine`, `fetchLocalDeviceVoices` |
| `voices_fetch_cloud.go` | 347 | Authenticated upstreams: `fetchDeepgramVoices`, `fetchInworldVoices`, `fetchMinimaxVoices` |

No behavior, endpoint, cache TTL, or response shape changed. Declaration set
19→19.

### Two lint classes, and why one became a real fix

**`noctx`** — `fetchLocalDeviceVoices` shelled out to `exec.Command("say", …)`.
The only caller is `HandleAudioVoices`, which has `r.Context()`. The function
now takes a `context.Context` and uses `CommandContext`, so a client that
disconnects during a voice-list request kills the subprocess instead of
leaving it to finish. This is a behaviour change in the correct direction, not
a lint appeasement: before, a cancelled request still waited for `say`.

**`ST1005` ×4** — capitalised error strings. These are **not** cosmetic here:
`voices_test.go:138` pins `"No Deepgram connection found"` verbatim as the JSON
error a client receives. Changing the text to satisfy the linter would break
the test and, worse, the contract the test exists to record. All four messages
keep their original text and carry `//nolint:staticcheck` with that reason
inline.

Refs #1516
