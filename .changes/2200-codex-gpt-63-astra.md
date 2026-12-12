### Added
- Registered `gpt-6.3-astra` and `gpt-6.3-astra[1m]` for `codex`/`cx`, and bumped `CodexCLIVersion` to `0.180.0` so the ChatGPT Codex backend accepts the new model (`minimal_client_version: 0.177.0`).

### Fixed
- The static model list now reports Codex reasoning levels and context windows under the public `cx/` prefix.

### Removed
- Dropped retired `gpt-daybreak-blue-latest` from the `codex`/`cx` catalog (now rejected with HTTP 400 by the ChatGPT Codex backend).
