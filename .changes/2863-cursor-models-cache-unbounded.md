### fix(cursor): sweep expired entries from the models catalog cache on insert

- Delete expired session keys under the same lock when `cursorFetchUsableModels` inserts a fresh catalog, mirroring `freePiPruneCooldownsLocked`: the cache is keyed by the per-session `x-session-id` header, so without the sweep every new client session leaked one parsed GetUsableModels catalog for the life of the process.
- Add `TestCursorModelsCacheSweepsExpiredOnInsert`: seed an entry expired via the `cursorLaneTime` clock, fetch models for a new session id against a stub upstream, and assert the cache holds exactly the fresh entry.
