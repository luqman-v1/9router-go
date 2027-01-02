### fix(security): background OAuth refresh writes are snapshot-guarded (GHSA-gchx-v9mh-5rg8)
- why: an in-flight refresh committed by ID only — a stale success overwrote a reconnected grant, a stale rejection parked it
- what: `UpdateOAuthDataIfUnchanged`/`RecordConnectionOAuthFailureIfUnchanged` write only on a snapshot match (bytes, sealed material, provider/authType/isActive); background refresh uses both and clears quarantine in the same write; reconnect merge shares the guarded writer and sheds the old park. Adapted from the reporter candidate (`ea380642`), narrowed to refresh/reconnect; CAS helpers registered in the PG suite (§4.H)
- how verified: `go test ./internal/db/ ./internal/proxy/oauth/` pass; new CAS/snapshot tests fail on base, pass after
