### feat(routing): tag-based connection routing via request metadata

- Requests can now steer which connection serves them with `metadata.tags` (comma-separated string or array; trimmed, lowercased, deduped) plus an optional `metadata.tag_match_mode` — or `tagMatchMode` — of `any` (default) or `all`. A tagged request excludes untagged connections; one that matches nothing is refused rather than silently broadened.
- Connections declare their tags in `providerSpecificData.tags` through the existing connections CRUD, so no migration or dashboard change is needed.
- Tags are advisory filtering on the eligible pool: the ordering strategies (weighted, least-busy, expiry-first, plan order) still rank the survivors, and requests without `metadata.tags` behave exactly as before.
