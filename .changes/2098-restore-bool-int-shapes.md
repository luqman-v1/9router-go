### Fixed

- The backup/restore path read every boolean column as "JSON bool or default",
  so a backup written before the exporter's `normalizeBool` (and any Node-era
  backup, which wrote SQLite's 0/1 integers) restored a **disabled** row as
  **enabled**: `boolToInt(0)` and `boolValue(0)` both answered 1/true. Both
  helpers now read the integer spellings as themselves — 0 stays 0, 1 stays 1 —
  and keep the historical true default only for a missing or non-numeric field.
  Same value shape, same answer, through both helpers, so a restored
  `apiKeys.hardCutoff` (INTEGER bind) and its `isActive` neighbours (BOOLEAN
  bind) cannot drift apart.

Refs #2098

