### fix(auth): set Secure on the cleared session cookie

- `ClearCookie` now takes the request and writes `Secure: secureCookie(r)`, matching the flag `SetCookie` set the session cookie with. CodeQL `go/cookie-secure-not-set` (alert #159) cleared.
