The OAuth refresh check no longer decodes the whole stored connection to read four strings from it.

## User-visible effect

No user-visible change. Every path that reads a connection's OAuth members answers exactly as before, including the shapes it refuses.

## The problem

`refreshOAuthTokenIfExpired` runs on the request path for every request routed through an OAuth connection. Inside it, `oauthRefreshNeeded` read the stored connection by id — which it must, because the single-flight refresh slot depends on seeing the freshest stored token — and then decoded the connection's whole JSON blob into a `map[string]any` to hand to `providers.ParseOAuthConnection`, which reads four strings out of it.

A stored connection is not four strings. It carries the provider plumbing, the quota counters, and a cached model catalogue, so that decode allocated a map plus a boxed value for every member of a document whose other members are discarded. The same blob-decoding pattern appeared a second time in the queued-caller path, which needs only `accessToken`.

## The change

`probeOAuthConnection` decodes the four members it needs — `accessToken`, `refreshToken`, `expiresAt`, `projectId` — into a struct, plus `apiKey` as a `*string` so an absent member stays distinguishable from one present but empty. Both call sites use it.

On a realistic stored connection:

| | before | after |
|---|---|---|
| bytes | 2,810 B/op | 496 B/op |
| allocations | 43/op | 2/op |
| time | 8.3 µs/op | 2.9 µs/op |

## Why this is safe rather than merely faster

The probe takes over only when it succeeds, and every shape it cannot read falls back to the code that ran before. Three details, each pinned by a test:

1. **A non-string where a string is expected.** A stored `accessToken: 123` makes the struct decode fail, so the probe refuses and the general path reads `""` for it exactly as it always did. `TestProbeOAuthConnectionMatchesTheGeneralPath` covers the number, object and bool variants of every member.
2. **`null`.** Unmarshaling `null` into a struct succeeds and leaves every field empty, which would look like a connection with no OAuth data where the general decode returns nil. The probe therefore checks the blob is a JSON object before decoding it, and refuses anything else.
3. **Presence versus emptiness.** The iFlow/Kiro check distinguishes a stored `apiKey` that is absent from one present but empty, which is why `APIKey` is a pointer.

The general decode is kept, not deleted: it is the fallback, and `providers.ParseOAuthConnection` remains the single definition of the four member names the probe mirrors — `TestProbeOAuthConnectionReadsTheStoredMemberNames` pins that agreement, including `projectId`'s lowercase p.

The OAuth connection's re-read stays a database read. That is deliberate, not an oversight: the single-flight refresh slot depends on seeing the freshest stored token, and the caller's own copy may be stale by design. Caching it would break the correctness of the whole refresh mechanism, so this PR takes the decode it can and leaves the query alone.
