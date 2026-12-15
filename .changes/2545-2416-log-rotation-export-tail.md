### ✨ FEATURES

- **feat(logs): app log rotation, retention, tail and export (Closes #2416)** —
  the operator-facing behavior from OmniRoute `src/lib/logRotation.ts` +
  `src/lib/logTail.ts` (operator behavior, not an upstream parity claim):

  - `internal/log/file.go`: the `LOG_FILE` sink now rotates on size
    (`APP_LOG_MAX_FILE_SIZE`, unit suffixes and a bare byte count both parse),
    renames to `<base>.<YYYY-MM-DD_HHMMSS><ext>`, and reopens the current path
    so logging continues uninterrupted; retention
    (`APP_LOG_RETENTION_DAYS`, default 7) and a rotated-file cap
    (`APP_LOG_MAX_FILES`, default 20) bound the directory even when the size
    limit never triggers; a periodic re-check
    (`APP_LOG_ROTATION_CHECK_INTERVAL_MS`, default 60000) catches growth during
    runtime and an oversize file left by the previous process rotates at
    startup. A failed rename or reopen keeps writing to the same file, as the
    reference documents.
  - `GET /api/translator/console-logs/tail?limit=` returns the end of the app
    log file, reading from the end in doubling windows (256 KiB first, 8 MiB
    scan bound) instead of the whole file; a missing file reads as an empty
    tail.
  - `GET /api/translator/console-logs/export` downloads the buffered console
    entries as one JSON attachment.