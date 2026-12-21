### 🐛 API-key expiry fails closed on an unparseable value

- `isApiKeyExpired` returned false for any `expiresAt` that was present but not RFC3339 (hand-edited DB, importer bug), so a corrupt row read as never-expiring on every request. A value the server cannot understand now expires the key — expiry is an access control, so it denies rather than allows. Empty `expiresAt` still means no expiry. The dashboard gate reads the same helper, so both auth lanes fail closed.
- Verified with a table-driven unit test over the helper plus a middleware test that a key with garbage `expiresAt` answers 401 `API key expired.` while a valid key still passes; the focused pair failed on the pre-fix build (`status = 200, want 401`) and passes after.
