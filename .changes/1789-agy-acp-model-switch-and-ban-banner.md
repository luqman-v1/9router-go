### fix(agy-acp): honour the requested model and fail loudly on a banned account

Two agy-acp defects surfaced while validating the provider against the real
`agy` 1.5.23 CLI (live capture 2026-12-03):

- **The requested model was ignored.** agy opens a session on the account
  default and ignores the `model` field of `session/new`; every turn therefore
  ran on `gemini-4-hydrogen-high` whatever the caller asked for. The
  connector now sends the standard ACP `session/set_model` right after
  `session/new` (and after the pool's background refill), so
  `agcpy/gemini-4-hydrogen-medium` really runs on the Medium level. A model
  the account does not offer is refused with a clear error instead of
  silently serving the default; an agy without `session/set_model` keeps
  working.
- **A banned account was billed as model output.** Google reports a
  permanent account ban as a `⚠` line followed by `end_turn`. That banner was
  not in the diagnostic marker set, so the turn was billed as a successful
  answer and the failover loop kept re-dialling the banned account. The ban
  banner and the missing-license banner are now recognised as faults and
  mapped to the policy error, which parks the account on the escalating
  lockout ladder and lets the router move on to the next one.

Verified live against the running gateway: a request for the banned account
is now parked for 24 h (`accountBanFailureCount=1`) and the next account
answers instead, and a mixed `high → medium → low → medium` sequence each
reach the requested level in the agy log.
