Honor the Session Timeout setting when issuing the dashboard session.

## User-visible effect

The Settings dropdown already offered 15 minutes, 1 hour, 24 hours, 7 days and
"Never (Stay signed in)", and saved the choice, but no Go code read it. Every
login issued a 24-hour JWT in a 24-hour cookie regardless of the selection, so
"never" still logged the operator out after a day. The selected lifetime now
decides both the token's `exp` and the cookie's `Max-Age`, and saving the
setting re-issues the operator's own cookie immediately instead of waiting for
the next login. "Never" carries no `exp` and a cookie at the 400-day cap
browsers honor; an unrecognized value is rejected rather than stored.

## The change

- `internal/auth/session.go`: `SessionTTL` / `SessionTTLValue` map the stored
  `sessionTimeout` to a lifetime (`never` is zero), and `Sign`, `SignWith` and
  `SetCookie` take that lifetime. A zero lifetime writes no `exp` claim and a
  `NeverSessionMaxAge` (400-day) cookie.
- `internal/handlers/dashboard/auth.go`, `setup.go`, the password-change path in
  `settings.go`, and the OIDC/SAML callbacks pass the configured lifetime.
- `settings.go` validates the value against the dropdown's closed set (400 on
  anything else), and after writing a changed `sessionTimeout` re-signs the
  caller's cookie so the current session adopts the new value now.
- Unset, unreadable, or unknown stored values still fall back to the 24-hour
  default, so existing installs and tokens are unaffected.

## Tests

- `TestHandleAuthLogin_HonorsSessionTimeout` — fails on the base commit
  (`15m`, `7d` and `never` all got `MaxAge 86400`; `never` still had an `exp`);
  passes after, including the token's `exp` matching each lifetime.
- `TestHandleUpdateSettings_ReissuesCookieOnSessionTimeoutChange` — fails on the
  base (no `Set-Cookie` when only `sessionTimeout` changes); passes after.
- `TestHandleUpdateSettings_RejectsUnknownSessionTimeout`,
  `TestSessionTTLValue`, `TestNeverTokenHasNoExpiry`,
  `TestSetCookieUsesConfiguredLifetime` — unit coverage for the mapping, the
  no-exp token, and the cookie lifetime.
- `go test ./internal/auth/ ./internal/handlers/dashboard/` — pass.
- Signature migration covered by compiling `internal/handlers`,
  `internal/middleware` and `internal/integration` tests.

## Limits

The setting applies to tokens issued (or re-issued by saving it) after the
change; a session on another device keeps the lifetime it was issued with until
it logs in again. "Never" is still revocable by a password change, the
revocation epoch, or a new JWT secret, and the cookie itself expires at the
browser's 400-day persisted-cookie cap.
