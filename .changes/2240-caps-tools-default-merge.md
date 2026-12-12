### fix(providers): keep default tool support when a capability row omits Tools

- Capability merging now keeps `DefaultCapabilities.Tools` for table rows that omit `Tools` instead of collapsing the value to false, matching the upstream spread `{...DEFAULT, ...caps}`.
- Added a regression test for omitted tools on exact-model, free-model, vision-only, and provider-scoped rows.
- Kept fail-closed `require_parameters` coverage honest: the embedding service kind (upstream `SERVICE_KIND_CAPABILITIES.embedding`) and the explicit `gpt-image-1` row declare `Tools:false`, so the gate still has models whose caps deny tools.