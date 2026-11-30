### fix(free-pi): honour the server's poll cadence and survive transient failures (Closes #1642)

Free-pi sign-in could stay on "Waiting for authorisation…" indefinitely after GitHub approved the device code. The UI polled on a fixed 5-second `setInterval`, ignored the server's `retry_after` (GitHub's `slow_down` signal), and stopped polling silently after three failed requests — leaving a spinner with no error and no way to resume.

- Replaced the fixed interval with a self-rescheduling timeout that treats `retry_after` as a floor on the poll interval, matching `free-pi-cli`'s `Math.max(interval, retryAfter)` sleep (`dennisonbertram/free-pi-cli` `src/auth-flow.ts`).
- Raised the transient-failure budget to six consecutive failures (the CLI's value) with linear backoff; terminal failures (410, exhausted budget) now show an explicit error instead of spinning.
- Poll immediately on launch and again when the tab returns to the foreground — background tabs have their timers throttled, and this modal is always backgrounded while the user approves on GitHub.
- Extracted the delay/stop decisions into a pure helper with table-driven unit tests (`web/src/lib/freepi-poll.test.ts`).

Verified: `bun test src scripts` (1124 pass), `bun run build`, `bun run ratchet:svelte -- --tsconfig tsconfig.app.json` (0 errors), a live Chromium e2e (`web/e2e/freepiPollCadence.test.ts`) proving immediate first poll, a honoured 6s `retryAfter`, recovery past three 502s, and the "Connected" panel, and live probes of `api.freepi.ai` confirming the wire shapes.
