### fix(db): DEK rewrap no longer writes the ciphertext column back

- `RewrapConnectionDEKs` re-read the row after rewrapping and wrote both
  columns through `SetConnectionSealed`, so a `sealOnWrite` landing between
  that read and the write-back (a token refresh racing the rotation) was
  replaced by the rewrap's stale snapshot — the newer credential silently
  destroyed. The rewrap now goes through the new narrow
  `Repo.SetConnectionWrappedDEK` (`UPDATE … SET <wrappedCol> = ?`,
  `RowsAffected` no-row check kept): a rewrap can never touch a ciphertext
  column, by construction.
- `TestRewrapConnectionDEKsNeverWritesCiphertext` pins the invariant with
  per-column SQLite triggers that fire on any UPDATE listing a ciphertext
  column in its SET clause — a value-diff guard stays silent because the old
  code wrote the identical ciphertext back.
