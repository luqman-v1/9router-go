### refactor(dashboard): split the provider node CRUD from its validation probes

`internal/handlers/dashboard/provider_nodes.go` was 920 LOC holding the CRUD
handlers and, in the same file, five live-network probes that only the
validate endpoint uses. Those probes share nothing with CRUD — no state, no
helpers — so the file now splits on that line:

| File | LOC | Domain |
|---|---:|---|
| `provider_nodes.go` | 208 | `ProviderNodeResponse`, `HandleGetProviderNodes`, `HandleDeleteProviderNode`, `providerNodePrefixConflict`, `providerNodeName` |
| `provider_nodes_write.go` | 386 | `HandleCreateProviderNode`, `HandleUpdateProviderNode`, `syncNodeConnections` |
| `provider_nodes_validate.go` | 377 | `HandleValidateProviderNode`, `writeNodeValidation`, the three `validate*CompatibleNode` probes, `embeddingDimension`, `isValidHTTPURL`, `loopbackRequestHosts`, `nodeRequestIsLocal`, and the three `validateNode*Message` mappers |

No behavior, route, request/response shape, or status-code change. Declaration
set 20→20.

### Lint on the moved code

- `errcheck` ×3 — `defer r.Body.Close()` → `defer func() { _ = r.Body.Close() }()`.
- `S1017` — `if strings.HasSuffix(base, "/messages") { base = base[:len(base)-len("/messages")] }`
  → `strings.TrimSuffix(strings.TrimSpace(baseURL), "/messages")`. The guard and
  the trim test the same suffix, so the collapse is exact.

Refs #1516
