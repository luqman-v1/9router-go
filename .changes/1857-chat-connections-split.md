### refactor(chat): split connection resolution by responsibility

`internal/handlers/chat/connections.go` was 1653 LOC mixing six concerns.
Split them along the boundaries the file's own function clusters already
follow:

- `connections.go` (1063) — routing core: proxy-pool resolution and rotation
  cursors, `getBestConnection*`, eligibility filters, session affinity, and
  `ApplyConnectionStrategy`/`selectByRecency`.
- `connections_config.go` (277) — upstream provider config: `GetProviderConfig`,
  `getProviderConfigCtx`, the Claude Messages lane switch, `resolveEdgeRelay`,
  `withClineIdentity`, `applyProviderOverrides`, `ProviderOverrideKey`.
- `connections_node.go` (258) — custom-node wire contract:
  `CompatibleNodeLaneURL`, the compatible-node lane table, `nodeWireOf`,
  `connectionAPIType`, `ChatCompletionsURL`, and the version-prefix helpers.
- `connections_auth.go` (137) — credentials: `ExtractAPIKey`,
  `resolveProviderAuthToken`, `NormalizeProviderToken`, `isClineWorkOSJWT`,
  `extractAssignedModel`.

No behavior, signature, or wire-contract change. Declaration set 58→58,
non-blank line multiset differs only by the three extra `package`/`import`
headers. Lint on the moved code surfaced one `QF1001` (De Morgan) in
`isClineWorkOSJWT`; rewritten to the equivalent positive form.

Refs #1516
