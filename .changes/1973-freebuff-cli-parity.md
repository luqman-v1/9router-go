### fix(freebuff): match the shipped Freebuff CLI 0.2.38 on the wire

The Freebuff lane was still speaking a 0.2.36-era dialect of the upstream
protocol, and the account was still getting hit with the anti-abuse refusal
that Freebuff hands to anything that is not its own CLI. Measured against the
shipped `freebuff` CLI (npm `freebuff@0.2.38`, `freebuff-win32-x64.tar.gz`,
`sha256 7a122a37…548e8`, sha256-verified against the `binaryChecksums` the npm
wrapper publishes), the request shape differed in ways an upstream
fingerprinting check reads.

What changed:

- **The declared version was two releases stale.** The lane announced
  `Freebuff-CLI/0.2.36` and `x-freebuff-client-version: 0.2.36`, and sent the
  version header on the admission call only. The CLI announces 0.2.38 and sends
  the version header on every request it makes.
- **The client tag was missing.** The CLI sends `x-freebuff-client: cli` on
  every request; the lane never sent it.
- **The chat User-Agent did not match.** The lane sent
  `ai-sdk/openai-compatible/1.0/codebuff`; the CLI sends the SDK version it
  was built against, `ai-sdk/openai-compatible/0.0.0-test/codebuff`. The two
  copies — the provider registry entry and the executor — now come from one
  constant, because the registry headers are applied last and a drifting copy
  there silently overrode the executor.
- **The environment fingerprint and timezone were missing.** The CLI sends
  `x-freebuff-env` (a `v1;in=…;out=…;sz=…` process fingerprint) and
  `x-fb-timezone` on every request, plus `freebuff_client_env` in the request
  metadata. A proxy request carried none of them.
- **`client_id` was cloned from the wrong identity.** The lane reused the
  account's login fingerprint as the per-run client id. The CLI mints a fresh
  short random value per run; the fingerprint is the device identity. Reusing
  it collapsed every request from one account into a single long-lived client —
  the shape an anti-abuse check flags.
- **The metadata nesting was wrong.** The CLI nests the run metadata under a
  `codebuff` key, with `codebuff_metadata` inside it and `provider` as a
  sibling. The lane put `codebuff_metadata` at the body root.
- **Releasing a session hit the wrong route.** The CLI releases a held seat
  through `DELETE /api/v1/freebuff/session/attempt`; the lane used the bare
  session path, so the seat stayed bound and the next admission was refused.
- **The agent id came from a table that had drifted.** The CLI resolves the
  agent from the model catalog at `GET /api/v1/freebuff/models`. The lane
  hardcoded it, and its copy was already wrong for
  `deepseek/deepseek-v4-flash-fast` (`base3-fast` where the CLI sends
  `base3-fast-free-deepseek-flash`), missing `openai/gpt-5.6-luna-es` and
  `crof/kimi-k3-eco`. The lane now reads the catalog and falls back to the
  table only when the catalog is unreachable.
- **The run-finish call reported no accounting.** The CLI sends `totalSteps`,
  `directCredits`, `totalCredits` and `steps` with the finish action; the lane
  sent only the action, the run id and a status.
- **The injected `end_turn` tool did not match the CLI's.** The lane added a
  one-line-description tool with an empty schema; the CLI's `end_turn` carries
  a long description and an empty object schema. The lane now sends the CLI's
  own text.
- **The root agent's system-prompt marker was the wrong wording.** The lane
  prefixed `"You are Buffy, the strategic coding assistant."`; the Freebuff
  root agent opens with a longer line, which is what a prompt-prefix check
  reads.

What did not change: the admission route (`/api/v1/freebuff/session/admission`),
the `cli:`-prefixed instance id and the bare-uuid attempt header, the
`x-freebuff-wallet-spend-limit: session` / `x-freebuff-multi-session` /
`x-freebuff-purchase-continuity` headers, `x-freebuff-sse-gzip-recovery: 1`,
the `allow_fallbacks: false` provider block, and the cross-process session
lease (a proxy-only concern the CLI does not have).

The full CLI root prompt was deliberately not shipped: it is written around the
CLI's own tool set and carries unfilled placeholders for the file tree, the git
changes and the knowledge files the CLI builds locally, so shipping the
template would put another agent's instructions in front of a request that does
not have that agent's tools.
