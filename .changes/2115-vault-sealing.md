### refactor(db): split the vault sealing layer out of vault.go

`internal/db/vault.go` was 657 LOC and held two layers: the vault bookkeeping the repo exposes (counts, rewrap, migration list, sealed-column accessors) and the sealing engine behind it (seal a payload, merge an existing slot, open a payload, hydrate a row, prepare a seal). The engine is one closed set of helpers with its own crypto/JSON concerns.

| File | LOC | Domain |
|---|---:|---|
| `vault.go` | 280 | vault handle, counts, rewrap, migration list, sealed-column accessors |
| `vault_sealing.go` | 377 | sealing engine: seal/merge/open payload, row hydrate, prepare seal |

The block moved verbatim (byte-identical to the original lines) within the same `db` package, so no caller changed and the existing vault tests run unedited. One `QueryRow` that the lint ratchet flags only once its line moves now uses `QueryRowContext(context.Background(), …)`, matching the package idiom for background reads; behavior is unchanged.

Verification:

```
go build ./internal/db/
go vet ./internal/db/
go test ./internal/db/ -run 'Vault|Seal' -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/db/   # 0 issues
go test ./... -count=1                            # full suite
```

Refs #1516
