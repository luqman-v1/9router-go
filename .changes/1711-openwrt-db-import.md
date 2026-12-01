### Added

- **OpenWrt: import a SQLite database from LuCI.** The 9router-go page takes a
  database either as an upload or as a path already on the router, and swaps it
  in safely: validate, back up the current file, stop the service, replace,
  start, and roll back if the gateway does not come up on the new one.

  - `9router-go db verify --file <path>` is the gate. It opens the file
    read-only, runs `PRAGMA integrity_check`, counts rows, and reports whether
    the tables the gateway needs are present — so a truncated copy, a renamed
    text file, and a database from another product are all refused before
    anything is touched. Its exit status is the answer, so the shell script does
    not parse output.
  - `9router-go-db import <file>` does the swap. The copy goes to a sibling and
    is renamed into place, so a reader never sees a half-written file and
    importing the database that is already installed works; the previous file is
    kept under `/etc/9router-go/import/`, and a start that does not come up
    restores it.
  - The LuCI endpoint reads an upload from the part's `fd` handle in 8 KB
    chunks — a single `read()` returns one buffer, and a 24 KB database arrived
    truncated and failed integrity_check for the wrong reason. The temp file is
    removed after the import either way.

### Verified

- OpenWrt 21.02.7 VM: a valid upload imports and the gateway restarts on it
  (confirmed by the dashboard rejecting the previous password and falling back
  to the built-in default, which only the imported file can cause); a valid
  path imports and keeps a timestamped backup; a text file, a zero-filled file,
  a missing path, and a SQLite file without the required tables are each
  refused with the current database untouched; a database whose schema the
  gateway cannot start on is rolled back to the previous file.
- `go test ./internal/dbmigrate/` covers `Verify` against a usable database, a
  non-SQLite file, and a truncated copy; `go test ./tools/ipkbuild/` pins the
  script into the package.
