### Trust inbox: durable operator notifications behind a dashboard bell

Added the trust inbox (issue #2664): a durable, per-condition notification store the dashboard TopBar bell reads, replacing one-shot visibility for operator-relevant conditions with persistent events.

- New `trustEvents` table (SQLite + PostgreSQL in the same PR) and `internal/db/trust_events.go` repo: record with dedupe (a `kind`+`subject`+`level` event is skipped while unread), list (`unreadOnly`, limit clamp), mark-read by id, read-all, and clear-subject — which marks the subject's unread events read and re-arms its producer condition.
- Quota-pressure producer: the budget gates (per-key budget in the limiter, provider-node spend budget) mirror every decision into the inbox — `warn` from 80% of the cap, `critical` at the cap, for any budget kind; usage dropping back below the threshold clears and re-arms. Recording is best-effort: a bounded context and an error-swallowing wrapper, so the request path can never fail or hang on it.
- Failed sign-in producer: the 5th failed dashboard sign-in from one IP inside the login fail window records a `security`/`critical` event (`Repeated failed sign-ins from <ip>`) via a best-effort sink wired from the dashboard handler.
- `GET /api/notifications?unread=1` → `{events, unread}`; `POST /api/notifications` with `action` ∈ `read | read-all | clear-subject | event` (generic intake restricted to the known inbox kinds, title truncated to 200 chars like Pro's route). Registered in both route tables.
- TopBar bell: unread badge, inbox panel with mark-read / mark-all-read / clear-subject, 30s poll.

Source: 9router-pro tag v0.5.109-pro.38 (`src/lib/trustEvents.js`, `src/app/api/notifications/route.js`), ported as operator-facing behaviour only — this is NOT an upstream-parity claim; decolua/9router has no trust inbox. The warn threshold is 80% per the issue contract (Pro's source file pins 0.9).

Verified: new repo/producer/handler tests fail on the pristine base worktree (GET /api/notifications 404) and pass after; e2e `web/e2e/notificationBell.test.ts` drives the real binary and fails on the base bundle (no bell); `go test ./...`, `golangci-lint --new-from-rev`, `bun run build`, `bun run check:svelte` (0 errors, baseline 0) and `oxlint --deny-warnings` all green.
