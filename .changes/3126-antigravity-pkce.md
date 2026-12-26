### OAuth

- Antigravity (and agy-acp) dashboard sign-ins now use PKCE: the authorize step issues an S256 `code_challenge` and keeps the verifier server-side in a bounded pending-login registry (5-minute TTL, 256 entries), and the token exchange requires the redirect_uri and state issued with that sign-in — unknown, expired or replayed states are rejected with 400 (upstream decolua/9router@131e4476b parity).
