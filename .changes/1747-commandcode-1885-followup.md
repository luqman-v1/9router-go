### feat(commandcode): CLI v1.88.5 usage cache fields, identity headers and CLI auto-import

The response-side and operator-facing half of upstream
decolua/9router@b114fa9f (the request bridge shipped separately).

- Usage carries the CLI v1.88.5 cache counts: `inputTokenDetails.cacheReadTokens`
  feeds `prompt_tokens_details.cached_tokens` and
  `inputTokenDetails.cacheWriteTokens` feeds `cache_creation_input_tokens`, on
  both the streamed record and the finish chunk. The pre-1.88.5 flat
  `cachedInputTokens` spelling stays readable and the nested spelling wins
  when both are present. Integer-typed counts are read as well as floats —
  the previous float64-only assertions silently dropped JSON integers.
- The identity headers move to CLI v1.88.5 (`x-command-code-version`) on the
  executor, the compatible-node forwarder and the registry default.
- `GET /api/oauth/commandcode/auto-import` reads
  `~/.commandcode/auth.json` (plus the Windows roaming profile) on the server
  host and returns the credential fields, which the Add-connection modal's
  "Auto-import from this host" button fills into the API-key form. The route
  is read-only and sits behind the dashboard session like the kiro and cursor
  auto-import routes.

Two existing assertions pinned the old `x-command-code-version 1.88.0` identity
and are re-scoped to 1.88.5 with the upstream citation (AGENTS.md §5.C.5): the
chat handler's header test and the integration NDJSON responder's identity
gate.

Deliberate divergences: upstream's `passthroughModels` flag has no Go
equivalent — this tree exposes the same "all upstream models" behaviour
through the provider's live `ModelsFetcher`; and the Claude
`output_config.effort → reasoning_effort` mapping is already a superset of
upstream's in `internal/translator/request.go`.
