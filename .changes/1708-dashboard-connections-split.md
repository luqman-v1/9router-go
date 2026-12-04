### Changed

- Split `internal/handlers/dashboard/connections.go` into same-package files by responsibility: list endpoints and usage-eligibility helpers, connection payload masking/sanitisation, create/update, reorder/export/delete, and the connection models listing. No behavior, endpoint, or payload-shape change; all dashboard tests are unchanged.

Refs #1516
