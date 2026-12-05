### refactor(handlers): split the two route surfaces out of the router

`internal/handlers/router.go` was 1024 LOC and held six functions: three that
mount a route surface, one that composes them, and two small helpers.

| File | LOC | Domain |
|---|---:|---|
| `router_routes.go` | 568 | `SetupRoutes` (public `/v1` surface, 207 lines) and `SetupDashboardRoutes` (dashboard `/api` surface, 340 lines) |
| `router.go` | 478 | `NewTokenSaverConfig`, `SetupConsoleLogRoutes`, `mountOAuthRoutes`, `SetupServerRouter` |

`SetupServerRouter` stays where it is because it is the composer: it calls the
two surfaces plus the OAuth mount and the console-log routes. Splitting a
function away from the file that only composes it would leave the reader
jumping between files to see the order routes are mounted in.

The seam is a decision boundary, not a line count. What a client can reach on
`/v1` and what the dashboard exposes are reviewed by different people for
different reasons; a change to either no longer carries the OAuth mount and the
console-log routes in the same diff.

### Zero code changes

Six functions before, six after, none missing, none duplicated. The
whitespace-normalised multiset over the original against both new files reports
**nothing removed** and seven added lines, all of them the new file's header
comment.

Imports were re-sorted by which side uses them: `auth`, `observ` and
`usagetracker` moved to the route file, `middleware` stayed with the composer.

### Verification

```
gofmt -l internal/handlers/                 # clean
go build ./internal/handlers/               # ok
golangci-lint --new-from-rev=origin/main    # 0 issues
go test ./internal/handlers/                # ok 5.9s
```

Refs #1516
