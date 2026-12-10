### proxy

- The Kiro live catalog refresh now sends the `TokenType` header for API-key and external-IdP credentials (upstream decolua/9router#ba2bbd68): those connections previously read as Builder ID sessions, drew `400 Invalid profileArn`, and silently fell back to the static catalog. The token-type rule moved to `providers.KiroTokenType`, shared with the request path so the two cannot drift.
- The catalog refresh also drops a stored `profileArn` for account-bound credentials (API key, IdP, external IdP) — it belongs to another account. OAuth/social connections keep sending it.
