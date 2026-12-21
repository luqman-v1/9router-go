### fix(translator): pass unmatched tools' tool-call arguments through untouched

- `sanitizeToolArgs` no longer decodes and re-marshals arguments for tools its sanitizer switch does not handle: the map round-trip re-encoded every integer through float64, silently corrupting values above 2^53 (`9007199254740993` read back as `9007199254740992`) and renormalizing float spellings on every tool call.
- The bare-JSON-string → `{"query": ...}` unwrap now only runs for the search/fetch tool families it was built for; other tools no longer gain a `query` key their schema does not declare (e.g. `Bash` receiving `"ls"`).
