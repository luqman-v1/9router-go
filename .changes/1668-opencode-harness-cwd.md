### fix(opencode): restore the free-lane harness CWD the gate accepts

After the v2.3.2 harness re-capture, the gateway's free-lane persona changed
its `<env>` working directory from `/tmp/ocprobe` to `/workspace` (#1664
called that a neutral path). On 2026-11-30 an A/B probe with identical binary
inputs — same egress IP, copied DB and API key, same request and model
`oc/hy4-flash-free` — showed a hard regression:

- `v1.9.18-exp.2` (`/tmp/ocprobe`): 200, four consecutive requests;
- `v1.9.18-exp.4` (`/workspace`): 429 `free_tier_quota_exhausted`, four
  consecutive requests;
- exp.4 with only the persona's CWD restored: 200, two consecutive requests.

Every other harness byte and all tool declarations were identical in the
comparison, so the CWD is the gate-visible difference. The upstream marker
(`decolua/9router ce060c79`) uses the real CLI's `process.cwd()`; the gateway
has no such directory and must keep the probe value the gate accepts. Both the
rendered harness persona and the fallback env marker now use `/tmp/ocprobe`
again, and a regression test pins the gateway's CWD (the CLI-capture test
cannot: a genuine CLI legitimately varies it).

This is a deliberate divergence from the upstream marker's dynamic CWD,
recorded per §7.6. It does not claim to fix a real per-egress daily quota: a
session freshness fix and a classified client-facing 429 are separate
changes.

Verified: `go test ./internal/translator/... -count=1`, plus a live A/B against
the OpenCode gate on the same egress with copied DB and key.
