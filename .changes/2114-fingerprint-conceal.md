### refactor(translator): split the fingerprint concealment out of fingerprint.go

`internal/translator/fingerprint.go` was 672 LOC and held two opposite directions of the same feature: concealing tool names on the way out, and restoring them on the way back. Concealment is the outbound half: the gated-tool check, the key/hash, renaming and reference retargeting.

| File | LOC | Domain |
|---|---:|---|
| `fingerprint.go` | 354 | tool-name restore: JSON, SSE and payload paths, context map, `jsonSliceAt` |
| `fingerprint_conceal.go` | 318 | concealment: gated-tool check, key, rename, reference retargeting, `ConcealFingerprintTools` |

The block moved verbatim (byte-identical to the original lines) within the same `translator` package, so no caller changed and the existing fingerprint tests run unedited. `jsonSliceAt` stays with the restore half because both use it. Only the imports each side needs were adjusted.

Verification:

```
go build ./internal/translator/
go vet ./internal/translator/
go test ./internal/translator/ -run 'Fingerprint|Conceal|Restore' -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/translator/   # 0 issues
go test ./... -count=1                    # full suite
```

Refs #1516
