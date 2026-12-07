### Added

- **AutoClaw credit balances on the Quota Tracker, per connection.** Each
  `autoclaw` OAuth connection now renders one credit-balance row per wallet
  bucket (Daily / Reward / Subscription / Fuel Pack / Other Points) on the
  page's own QuotaTable — the `💰 Credit: <n> credits` shape deepseek and
  ollama use — instead of only the collected desktop snapshot card. The new
  fetcher (`fetchAutoclawUsage`) reads the identity gateway's asset wallets
  (`GET /agent-assetmgr/api/v2/wallets?biz_app_id=autoclaw`) with the managed
  MD5 sign envelope, enriches each bucket with its wallet-instance
  `effective_at` as the reset countdown, and derives the new-user campaign
  day (`AutoClaw (Day N/7)`) from the newest ledger credit. `autoclaw` joins
  `usageSupportedProviders`, so the connections appear in the tracker like
  every other OAuth provider; the existing snapshot card
  (`GET /api/usage/autoclaw-credits`) is untouched and keeps rendering
  alongside. A drained daily grant still renders its 0 row rather than
  vanishing.

### Verification

- `go test ./internal/handlers/dashboard/ -count=1` — ok (95.5s), including
  new cases: wallet rows render as credit balances with the campaign day in
  the plan, a 401 answers bare re-authorize, dispatch through
  `fetchProviderUsage` carries `isCreditBalance`/`currency` to the frontend,
  and an `autoclaw` oauth connection is usage-eligible (apikey stays out).
- `cd web && bun test src/components/quota/` — 42 pass, including new
  autoclaw parse cases (credit rows + bare error message).
- `go vet ./internal/handlers/dashboard/` clean; `gofmt` clean;
  `bun run build` passes; `go build ./cmd/9router-go/` passes.
- Live smoke against the real gateway with a backup credential: wallets
  return `reward 1462 (display)`, `daily 0 (display:false)`, instances
  `campaign 1462 active` — the exact rows the tracker draws.
