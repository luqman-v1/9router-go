### fix(aws): deduplicate mixed-case SigV4 headers and redact credentials case-insensitively

- Sort raw header names deterministically and deduplicate lowercased names in `canonicalHeaders` (joining duplicate values with `,` cleanly instead of emitting repeated entries in `SignedHeaders`).
- Filter caller overrides for `host`, `x-amz-date`, `authorization`, and active `x-amz-security-token` case-insensitively in `signRequestAt`.
- Update `RedactSignedHeaders` to match `Authorization` and `x-amz-security-token` via `strings.EqualFold` so mixed-case secret headers are never logged unredacted.
