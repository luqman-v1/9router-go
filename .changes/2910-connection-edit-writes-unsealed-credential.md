### fix(security): seal credentials written through the dashboard connection edit path

- `UpdateProviderConnection` now seals before the full-row write like every other providerConnections writer: the dashboard edit handler merges a rotated `apiKey` into the payload, and a verbatim write left the new plaintext credential in `data` at rest while the sealed columns kept the old one — the next hydrate then re-injected the old key over the rotation (#2807).
- The rotated credential now moves into the sealed columns and `data` keeps only the redacted form; vault-less installs store `data` unchanged.
