### fix(kiro): send the shared IDE identity from the catalog and usage callers

Upstream parity: decolua/9router@ada236da.

- The live model catalog identified itself as `KiroIDE-0.10.32` and the usage/quota reads sent `aws-sdk-js/1.0.0 KiroIDE` with no version at all, so Kiro's client-version gate answered "This version of Kiro is no longer supported" (upstream #5613) where upstream succeeded.
- Both callers now build their identity from the shared `internal/proxy/kiroidentity` builder the refresh path already uses: `KiroIDE-1.4.154` with the runtime SDK client naming (`codewhispererruntime/N,E`), applied to every usage attempt.
- The machine id stays a sha256 of the account seed, so no raw credential reaches a header.
- Verified red on base (stale identity in the request headers) and green with `TestFetchKiroLiveCatalogSendsSharedIDEIdentity` + `TestFetchKiroUsageSendsSharedIDEIdentity`; the chat, dashboard and integration suites pass.