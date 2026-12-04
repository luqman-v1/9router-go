### Changed

- Split `internal/handlers/dashboard/settings.go` into same-package files by responsibility: settings CRUD and validation, the proxy probe endpoint, database export/import, and the import/export conversion helpers. The moved database calls now use `ExecContext` so a cancelled import stops at the statement it is on. No behavior, endpoint, or payload-shape change; all dashboard tests are unchanged.

Refs #1516
