### Fixed

- PostgreSQL import: a JSONL record that omits a column no longer emits a bind placeholder for it. The placeholder was written before the key check, producing `$2DEFAULT` — one placeholder more than the argument list carries — so PostgreSQL rejected the statement instead of applying the column default.
