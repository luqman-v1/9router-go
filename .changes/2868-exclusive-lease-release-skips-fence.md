### fix(chat): fence exclusive-lease release on the generation the request holds

- Capture the generation an acquire-mode request actually claimed into its `exclusiveLeaseCtx` in `claimForRequest` and make `exclusiveLeaseTracker.end` require an exact generation match in both modes — a generation-0 release used to bypass the fence entirely and end a newer lease of the same owner claimed while the releasee was still in flight (its later picks lost the pin and answered `409 LEASE_REQUIRED`).
- A request that never claimed now releases nothing (minted generations start at 1, so gen 0 matches nothing) instead of ending whatever the owner currently holds.
- Add `TestExclusiveLease_AcquireReleaseDoesNotKillNewerLease` proving an acquire request's release leaves a newer same-owner lease intact and its fenced picks accepted (RED on the pre-fix tree, GREEN here).
