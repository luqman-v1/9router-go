### feat(endpoint): edit API key name and note

- `PUT /api/keys/{id}` now accepts an operator-facing `note` (trimmed, capped at 1000 chars like `name`), and `GET /api/keys` echoes it per row — annotate a key without recreating it.
- Additive `note TEXT DEFAULT ''` column on `apiKeys`, declared in `goOnlyColumns` and the PostgreSQL mirror, added by the existing `EnsureAdditiveColumns` pass.
- Update semantics match the existing name field exactly: pointer, omitted = untouched, empty = deliberate clear.
- Source: issue #2318 (upstream decolua/9router `7dc92335` — the name half was already here, the note half was missing).
