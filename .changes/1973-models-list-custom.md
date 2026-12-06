### refactor(chat): split custom-model publication out of the models list

After the visibility slice, `internal/handlers/chat/models_list.go` is 904 LOC
and still carried the custom-model rows: publishing them, registering the
capabilities they declare, and resolving their token limits.

| File | LOC | Domain |
|---|---:|---|
| `models_list.go` | 724 | result assembly, per-connection expansion, static catalog dump |
| `models_list_custom.go` | 194 | custom-row publication, capability registration, declared token limits |

179 lines moved verbatim in the same package (`appendLooseCustomModels`,
`registerCustomModelCaps`, `declaredTokenLimits`, `declaredTokenLimitsFor`,
`fillTokenLimitGaps`, `optionalTokenLimit`). No signature or behaviour change:
the orphan filter, the hidden-provider skip, and the declared → capability →
substring token-limit precedence are unchanged.

Verification:

```
go build ./...
go test ./internal/handlers/chat/... -count=1 -timeout 1800s -p 1   # 2264 pass
go test ./... -count=1 -timeout 1800s                               # 11148 pass, 80 packages
go vet ./internal/handlers/chat/...
```

Refs #1516
