### fix(oauth): keep the AutoClaw loopback listener alive across concurrent logins

`internal/handlers/oauth/autoclaw_loopback.go` served every AutoClaw login from one shared `localhost:18432` listener, but `ServeHTTP` called `go s.stop()` after relaying a callback, so the first callback closed the port. A second login started while the first was still pending had its provider redirect refused (`dial tcp [::1]:18432: connect: connection refused`) and that authorization hung until its own timeout.

The listener is now reference counted. `start()` takes one waiter per authorize call (and holds the mutex across the bind, so two concurrent authorize calls can no longer both claim the port and one of them fail with `bind: address already in use` against a listener this process already owns), a served callback releases one waiter, and the listener closes only when the last waiter leaves. The idle timer still arms from the most recent login, so a login whose callback never arrives cannot hold the port or a waiter forever, and the authorize error paths release their waiter immediately rather than waiting out the idle window.

Verification:

```
go test ./internal/handlers/oauth/ -run 'TestAutoclawLoopback' -count=1 -v
go test ./internal/handlers/oauth/ -count=1
go test -race ./internal/handlers/oauth/ -count=1
gofmt -s -l internal/handlers/oauth/autoclaw_loopback.go internal/handlers/oauth/autoclaw_loopback_test.go internal/handlers/oauth/autoclaw.go
```

With `go s.release()` reverted to `go s.stop()` and everything else unchanged, `TestAutoclawLoopbackServesConcurrentLogins` fails with `callback for login-b: Get "http://127.0.0.1:<port>/auth/callback-zai?state=login-b&code=code-login-b": dial tcp 127.0.0.1:<port>: connect: connection refused`. The same three tests also fail to compile on unmodified `origin/main` (`undefined: newAutoclawLoopbackServer`). On this branch all three pass.

Refs #2035