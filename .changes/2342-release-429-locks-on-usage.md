### fix(auth): release 429 model locks once usage shows quota is back

- A usage read that proves a connection's quota is available again now releases that connection's 429 cooldown instead of leaving it parked until the stored deadline expires — covering windows that reset early and grants bought in the vendor app (upstream d70dace4, #2320).
- Only a 429 is undone: credential strikes (401/403) keep their locks, OAuth parks (`oauthLockedUntil`, `reauth_required`) are untouched, and a depleted, unlimited-only or errored usage payload changes nothing.
- A 429 that lands while the usage read is in flight wins: the row is re-read afterwards and a newer error timestamp cancels the release.
