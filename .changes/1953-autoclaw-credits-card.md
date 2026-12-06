### Added

- **AutoClaw Credits on the Usage page.** A card shows the AutoClaw desktop agent's Zai account credits — current total, reward points, recent spent/earned and the last ledger rows (model calls with their point cost). AutoClaw keeps its balance behind a private IPC bridge, so a local collector (`~/.ciel/bin/autoclaw-credits-snapshot.mjs`, on a 5-minute systemd timer) reads the app's Credits panel over its CDP port and writes `~/.ciel/state/autoclaw-credits.json`; the new `GET /api/usage/autoclaw-credits` serves that snapshot (404 when absent, `AUTOCLAW_SNAPSHOT` overrides the path) and the card renders nothing when it is missing, so a host without AutoClaw sees no change.

### Verification

- `go test -count=1 ./internal/handlers/dashboard/` — ok (30.9s), including new cases: snapshot served with the ledger fields and `Cache-Control: no-store`, missing and unreadable snapshots answering 404.
- `cd web && bunx svelte-check --threshold error` — 0 errors; `bun run build` passes.
- Live: `curl http://127.0.0.1:20140/api/usage/autoclaw-credits` returns the collector's snapshot (`total: 1118` plus the ledger), and the card renders from it (screenshots). One route-order note: the static `/api/usage/autoclaw-credits` route is registered before `/usage/{connectionId}` in both route tables — registering it in the tests-only table alone made the live server answer `connection not found`.
- Before/after screenshots in `docs/pr1953-screenshots/`.
