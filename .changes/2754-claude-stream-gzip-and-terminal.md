### Fixed

- **Claude** — Decode gzip SSE on the OAuth transport when the upstream ignores `Accept-Encoding: identity`. On the tool-name restoration path, treat a delivered `message_stop` as success and report truncated streams that never delivered it.
