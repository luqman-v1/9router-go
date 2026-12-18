### feat(apikeys): key-template lifecycle with snapshot-from-key and preview

OmniRoute key-templates port (issue #2707): named, reusable API-key policy snapshots beside the per-key policy editor.

- `GET /api/key-templates` lists templates and reports corrupt stored policies as `unreadable` entries instead of failing the list.
- `POST /api/key-templates` creates from a policy body or from a live key (`fromKeyId`); duplicate names conflict with 409 `TEMPLATE_NAME_CONFLICT`, case-insensitively.
- `POST /api/key-templates/preview` normalizes a submitted policy with structured `issues`, or snapshots a live key; no key is created.
- Snapshots convert a fixed expiry into a relative lifetime from creation (warning `EXPIRY_CONVERTED_TO_RELATIVE`) and warn on expired (`KEY_EXPIRED`) or underivable (`EXPIRY_NOT_DERIVABLE`) source expiries; those two demand acknowledgement via `acknowledge: [codes]` before the create is accepted (409 `ACKNOWLEDGEMENT_REQUIRED`).
- Stale references (a `planId` the plan table no longer resolves) return as structured non-blocking issues, never 500s.
- Storage: new Go-only `key_templates` table (SQLite `keiRouterTables` + PostgreSQL mirror), one JSON policy document per row so the policy shape can grow without a migration; names are unique case-insensitively (`COLLATE NOCASE` / `LOWER(name)`).
- Deliberate divergences from OmniRoute: the policy document covers this fork's governance axes (rate limits, quota, queue timeout, per-period budget, context ceiling, plan reference, model allowlist) — OmniRoute's SSO identities, quota pools, reasoning rules and billing teams have no seam here; a key's name, note and metadata are annotations about that key and are never captured; templates are value snapshots and the issue's contract names no update/delete endpoints, so none ship.
