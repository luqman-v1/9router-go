### 🐛 Tunnel: Disable no longer releases the spawn guard mid-Enable

- Disable (dashboard toggle) force-cleared the tunnel's `spawnInProgress` flag while an Enable was still in flight, so a Disable-then-Enable could start a second cloudflared against the same origin port — which the first Enable's failure path then killed.
- The in-flight Enable now unwinds on its own through the cancel token within one health-probe interval; until then a new start correctly answers `ErrSpawnInProgress` (HTTP 409 retry hint) instead of double-spawning.
- Verified with `TestDisableDuringEnableHoldsSpawnGuard`: a blocked spawn stub holds the guard through a Disable, the second start is refused, and the guard clears when the blocked Enable unwinds.
