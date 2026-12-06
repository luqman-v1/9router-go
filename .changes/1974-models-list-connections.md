### refactor(chat): split the per-connection model expansion out of the models list

`internal/handlers/chat/models_list.go` still carried the per-connection branch
of the catalog build — a single 289-line function that merges one connection's
pinned list, live catalogue, static registry, custom rows and alias targets —
inside the builders that decide which connections to visit.

| File | LOC | Domain |
|---|---:|---|
| `models_list.go` | 431 | result assembly, connection selection, static/noAuth catalog dump |
| `models_list_connections.go` | 309 | one connection's model set: pinned ids, live feed, registry, custom rows, alias targets |

289 lines moved verbatim in the same package (`appendConnectionModels`). No
signature or behaviour change: the enabledModels whitelist, the live-vs-static
token-limit precedence, the Mistral Vibe lane and the qualifier-strip rule are
unchanged. `models_list.go` is now under the 500-line review threshold.

Verification:

```
go build ./...
go test ./internal/handlers/chat/... -count=1 -timeout 1800s -p 1   # 2264 pass
go test ./... -count=1 -timeout 1800s                               # 11133 pass
go vet ./internal/handlers/chat/...
```

Refs #1516
