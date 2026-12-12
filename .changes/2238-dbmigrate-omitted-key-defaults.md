### fix(dbmigrate): import omitted JSONL keys as column defaults

- A later JSONL row omitting a key was imported as an explicit NULL.
- It now emits PostgreSQL's `DEFAULT`, matching the contract documented on ReadJSONL.
- Verified with the dbmigrate suite; PostgreSQL end-to-end coverage is integration-gated and flagged, not faked locally.