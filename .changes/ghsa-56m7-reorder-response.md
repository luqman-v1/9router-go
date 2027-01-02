### fix(security): reorder endpoint returns only connection refs, no credential data (GHSA-56m7-5v55-3p4r)
- why: `HandleReorderConnection` returned the raw provider-connection rows (including the `Data` credential JSON) to any caller authorized for the route, on both `/api/connections/{id}/reorder` and `/api/providers/{id}/reorder`
- what: both reorder branches now return `{id, provider, priority}` refs only; the dashboard already refetches the pool after reordering, and the TypeScript response type is updated to match. Regression test seeds recognisable apiKeys in `Data` and pins that neither the named-target nor the direction form leaks them
- how verified: `go test ./internal/handlers/dashboard/ -run TestHandleReorderConnection` (pass)
