### feat(auth): TOTP two-factor for dashboard login

9router-pro v0.5.109-pro.38 parity (`src/lib/auth/totp.js` + the login route): the dashboard password login can now demand a second factor. Behaviour ported from Pro, not an upstream decolua/9router parity claim.

- RFC 6238 TOTP (SHA-1, 6 digits, 30 s step, ±1 step of clock skew) on `crypto/hmac` + `sha1` + `encoding/base32` — no new dependency.
- Two-step setup from Settings → Security: the pending secret + otpauth URI + 10 backup codes are shown once; nothing is enforced until `enable` proves a valid code.
- Backup codes are single-use, stored as SHA-256 hashes, and accepted in place of an authenticator code at login and on disable.
- With 2FA armed, a password-only login answers 401 `totpRequired` with no session cookie, and the attempt counts toward the existing login lockout.
- The config lives in its own kv scope (`totp`), so a `PATCH /api/settings` can neither read nor overwrite it; the endpoints are always-protected (session cookie or CLI token, never a client API key).
