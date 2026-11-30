### fix(opencode): rotate a fresh free session on the first 429, and name egress exhaustion

An `omp` request to `oc/mimo-v2.6-flash-free` answered `429 Free usage limit
reached` in 652 ms with ttft 0 while the OpenCode CLI answered the same model
from the same egress in the same minute. REA inspection of the CLI executable
and its SQLite session database showed the difference was the session: the CLI
opened a fresh `ses_…` conversation, while the gateway used a router-minted
stable session. `FreeUsageLimitError` is the gate's per-session/per-egress quota
verdict; the request shape was valid (the CLI harness is byte-exact and the
endpoint matches upstream).

`opencodeSessionRotation` gated the rotation hook on
`StableOpenCodeSessionEstablished`, which only becomes true after the session's
second use. A first request on a newly opened conversation therefore got no
rotation hook at all and surfaced the 429 immediately even though a fresh
session would have recovered it. Every router-owned stable session now carries
the hook, including the first use; client-supplied native `ses_` ids and keyed
lanes remain client-owned.

The replay is still bounded to one extra round-trip. When the fresh session is
refused too, the verdict is logged as `class=egress_quota` (wait for the reset
or change IP) rather than another session verdict; a non-quota replay failure
logs `class=replay_failed`. The classified 429 is unchanged for the client.

Verification: `TestOpencodeSessionRotation_FreshSessionIsRotatable` and
`TestForwardOpenCodeRotating_FreshSessionStopsAfterOneReplay` fail on base
`bca8ea25` (`a fresh router-owned session must still have a rotation hook`) and
pass with the fix. Narrow `go test ./internal/proxy/executor/... ./internal/proxy/...`
over the rotation, session, retry and header tests passes; `gofmt` clean.
