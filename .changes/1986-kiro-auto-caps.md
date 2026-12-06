### fix(chat): resolve provider aliases in the capacity lookup; kiro auto is vision-capable

Two gaps kept image turns off Kiro.

`providerCapabilities["kiro"]` had no `"auto"` entry. `auto` is Kiro's router
mode, not a model in the synced catalog, so nothing else resolves it:
`GetCapabilitiesForModel("kiro", "auto")` returned `Vision: false` and the
request's vision hard requirement was never satisfied.

`modelSatisfiesHard` split `provider/model` and looked capabilities up without
resolving the provider alias. Pool members and combos use the operator-facing
spelling (`kr/...`) while the capability tables are keyed by provider id, so
`kr/auto` never satisfied a vision requirement — `kr/gpt-5.6-sol` only worked by
accident through the generic model-name pattern row.

Verification:

```
go test ./internal/handlers/chat/ -run 'TestKiroAutoResolvesVision|TestModelSatisfiesHardResolvesProviderAlias'
   # red on base (kiro/auto false, kr/auto false), green after
go test ./internal/providers/ ./internal/handlers/chat/ -count=1   # ok
```

Upstream decolua/9router `3f10b90c0fc83911ebff7440eafcc92c949bd1a1`.

Closes #1968
