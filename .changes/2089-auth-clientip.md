### refactor(auth): split client-IP resolution out of session.go

`internal/auth/session.go` was 678 LOC and carried three domains: the signed session token and cookie, the login-failure limiter, and the client-IP resolution the limiter keys on. The IP block is self-contained: CIDR parsing, the Cloudflare and trusted-proxy defaults, prefix membership, and the two resolvers.

| File | LOC | Domain |
|---|---:|---|
| `session.go` | 512 | token signing/verification, claims, cookies, login limiter |
| `clientip.go` | 175 | CIDR lists, trusted/Cloudflare defaults, client-IP resolution |

The block moved verbatim (byte-identical to the original lines) within the same `auth` package, so no caller changed; only the imports each side needs were adjusted. Existing auth tests run unedited.

Verification:

```
go build ./internal/auth/
go vet ./internal/auth/
go test ./internal/auth/ -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/auth/   # 0 issues
go test ./... -count=1              # full suite
```

Refs #1516
