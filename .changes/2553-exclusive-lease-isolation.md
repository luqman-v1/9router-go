### feat(auth): exclusive credential lease isolation (Closes #2408)

Port of the OmniRoute isolation contract (`src/lib/exclusiveLeaseIsolation.ts`,
`src/lib/db/exclusiveConnectionLeases.ts`,
`src/sse/services/exclusiveConnectionLeasePolicy.ts`,
`src/sse/services/leaseContext.ts` — a sanctioned operator-behavior
reference per AGENTS.md, not upstream parity):

- Which class leases: an API key carrying the `lease:exclusive` scope and an
  explicit `allowedConnections` list (validated at the key write, refused 403
  at the request boundary when configured without one).
- What a lease blocks: the leased connection is invisible to every other
  caller — unmanaged requests rotate past it, and auxiliary activity
  (probes, pings, media pins, client `x-connection-id` pins) fails closed on
  it instead of spending the lessee's account.
- What a lease sticks: the owner's own requests stay pinned to the leased
  connection for the lease TTL (120s default, clamped 1s–30m); a request
  presenting a generation is fenced — 409 `LEASE_REQUIRED` / `LEASE_FENCE_STALE`
  / `LEASE_CONNECTION_MISMATCH` — and when every candidate is leased the
  answer is 429 `LEASE_CAPACITY_UNAVAILABLE` with Retry-After at the soonest
  expiry.
- Leases end with contract reasons (`OWNER_EXIT`, `CLIENT_CANCELLED`,
  `HEALTH_OR_COOLDOWN`, `CONNECTION_INELIGIBLE`, `TTL_EXPIRED`) and are
  released when the request ends; state is per-process like the sticky and
  least-busy tables beside it.

Wire names follow the spec: `X-OmniRoute-Lease-Owner` /
`X-OmniRoute-Lease-Generation`. The Go lease is per-process state, not a
cross-process DB lease as in the TypeScript reference; two processes serving
one provider keep separate leases.