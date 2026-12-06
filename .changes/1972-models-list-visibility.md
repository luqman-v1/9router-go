### refactor(chat): split provider visibility out of the models list

`internal/handlers/chat/models_list.go` was 1061 LOC and carried the catalog
builders next to the predicates that decide which providers are offered and
which can actually serve.

| File | LOC | Domain |
|---|---:|---|
| `models_list.go` | 904 | result assembly, per-connection expansion, static/custom model merge |
| `models_list_visibility.go` | 172 | disabled-model index, hidden-provider rule, usable-provider and connection sets |

157 lines moved verbatim in the same package (`disabledModelIndex`,
`modelDisabled`, `connectedProviderIDs`, `hiddenProvider`, `isUsableProvider`,
`activeConnections`, `allConnections`). No signature, header or behaviour
change: the `?all=1` dump, the hidden-provider skip and the `#46` empty-list
gate all keep the same inputs.

Verification:

```
go build ./...
go test ./internal/handlers/chat/... -count=1 -timeout 1800s -p 1   # 2264 pass
go test ./... -count=1 -timeout 1800s                               # 11144 pass, 81 packages
go vet ./internal/handlers/chat/...
```

Refs #1516
