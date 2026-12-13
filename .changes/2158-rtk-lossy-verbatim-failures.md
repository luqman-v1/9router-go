### TokenSaver / RTK

- Test-failure output is now kept verbatim: `CompressTextDetailedWithCommand` detects pytest (`=+ FAILURES/ERRORS =+`) and Go test (`--- FAIL:`) payloads and returns them untrimmed, before any line-capped filter can drop failure diff lines (`expected/got/actual/diff:` etc., now also matched by the `test-go.json`/`test-pytest.json` include patterns).
- Lossy catch-all filters are skipped for content-only autodetect (empty command), matching upstream `DISABLED_FILTERS` (smart-truncate / generic-output): unrecognized tool output is no longer silently truncated by the generic filter; `git status`/`git diff` lines no longer match `git` filters merely from the word "status" (guard requires `On branch `/`Changes not staged`/`Untracked files`, so padded status lines like ` 123 file changed` stay untouched).
- Line deduplication and error preservation are unchanged; `git status` JSON gains no rewrite.
