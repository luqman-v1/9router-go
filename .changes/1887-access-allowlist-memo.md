The access gate reads a key's allowlist once per request instead of once per model it tries.

## User-visible effect

No user-visible change. What a key may reach is decided by exactly the same reads, answered once per request instead of once per attempt.

## The problem

`effectiveAllowedModels` runs two queries — the key's own allowlist rows, then its plan's patterns — and both fail closed. `checkModelAccessCtx` calls it, and a request that falls back across models asks for the same key once per attempt. The profile puts `checkModelAccessCtx` at 7.4% and `accessCandidatesCtx` at 7.1% of a request's allocations, and the shape behind that is the same two policy queries answered again and again for a key whose policy cannot change inside a request.

## The change

`requestAllowedModelsHolder` memoizes the answer per request, installed by `withRequestMemos` alongside the settings, resolution, jailbreak and connection memos that are already there. Both readers — `checkModelAccessCtx` and `filterModelsByAccess` — go through `allowedModelsForRequest`.

It follows the resolution memo's shape exactly: a context holder, an idempotent installer, and a context without a holder reads per call as before.

## The security half, and why a memo is right here

The error is memoized alongside the patterns. A policy read that failed fail-closed must keep failing for the rest of the request — a memo that answered the failure once and then succeeded would turn a fail-closed read into a fail-open one on the retry. That is the same discipline the resolution memo already applies to its own errors.

The memo is per request, not shared across them, and it never outlives the request that populated it: a context with no holder reads fresh policy, which is what the next request gets.

## Tests

- `TestAllowedModelsForRequestReadsOncePerKey` — the same key asked three times inside one request reads once, and a second key still reads its own.
- `TestAllowedModelsForRequestWithoutAHolderReadsEveryTime` — without a holder every read goes to the loader, so background callers see fresh policy rather than a memo that is not theirs.
- `TestAllowedModelsForRequestMemoizesFailClosed` — a seated failure is answered twice, and nothing is read to reach it: the key's rows are intact, so only the memo could have produced that error.
- `TestAllowedModelsForRequestHandlesNoKey` — no key means no policy to read, with or without a holder.
- `TestWithRequestMemosInstallsTheAllowlistHolder` — the shared installer installs it, and re-installing keeps the holder.
- `TestEnforceModelAccessReadsTheAllowlistOnceAcrossManyModels` — the end-to-end shape: three checks in one request, the rows change under them, the memoized answer still holds for the rest of that request, and the next request sees the new policy.

The proofs work by changing the rows behind the loader and showing what the memo answers, rather than by counting calls, because the repository is a concrete type and cannot be wrapped.
