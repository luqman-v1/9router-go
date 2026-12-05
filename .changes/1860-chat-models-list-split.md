### refactor(chat): split the models list by catalog, combo and assembly

`internal/handlers/chat/models_list.go` was 1636 LOC covering three layers
that only meet through `ModelInfoObject`. Split them:

- `models_list.go` (1065) — assembly: `buildModelsList*`, the per-connection
  and no-auth catalog appenders, custom-model registration, token-limit fill,
  and the alias/node-prefix lookups.
- `models_list_kind.go` (223) — classification: `ModelInfoObject`,
  `ConnectionHasCredential`, the LLM-id heuristics, service-kind tables,
  `connectionModelData`, and the list mode/result types.
- `models_list_combo.go` (373) — combo seats: the combo index, seat
  capability/limit folding, `CombosModelBucket`, `appendCombos`,
  `aggregateComboCapabilities`, `liveCapabilityLeaf`.

Also drop `connectionHasCredential`, a package-local wrapper with zero
references anywhere in the tree (the exported `ConnectionHasCredential` is
what callers use). It was already flagged `unused` by the full lint baseline;
moving it would have made it a new finding.

No behavior, signature, or `/v1/models` contract change. Declaration set
58→58 minus the dead wrapper.

Refs #1516
