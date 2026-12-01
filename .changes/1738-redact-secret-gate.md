### Fixed

- **The stored-secret gate covers every labelled-secret spelling** (guardrails). `labelledSecretRe` accepts its labels with an optional `_` or `-` separator, so `access[_-]?token` covers `access_token`, `access-token` **and** `accesstoken` — and the first pass of the PR #1737 gate shipped the samples, not the grammar: `accesstoken` and the auth family's separated spellings were missing, so a stored request detail carrying either skipped the walk and persisted the credential in cleartext. The literal list now matches the grammar exactly, pinned by `TestSecretGateCoversEveryLabelledSpelling`, which walks all 26 spellings and asserts each one both fires the detector and fires the gate — a future regex edit that stops matching a spelling, or a literal dropped from the list, fails CI.

### Verification

- `go test -count=5 ./internal/handlers/chat/ -run 'Redact|Secret|PastedCredential'` — pass repeatedly: masking of every credential shape, the clean fast path keeping its typed values, and the LogUsage detail rows.
- The spelling test fails on merged `main` with `accesstoken`/`auth_token`/`auth-token` reported as gate misses — that is the leak this PR closes.
- Fixes a flaky assertion in the clean-path test shipped by #1737: it compared two marshals of the same map, and this harness's json marshal orders map keys nondeterministically, so it passed or failed on map-iteration luck. `reflect.DeepEqual` is order-independent and still fails if the walk runs.
- `go vet` clean; all `CROSS_TARGETS` pairs build with cgo off; the full suite shows only this host's catalogued environmental failures.