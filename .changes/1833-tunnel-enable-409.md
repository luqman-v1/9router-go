### fix(tunnel): a dropped dashboard request cancelled a tunnel start
**Start reported 500 while the tunnel was still coming up.**
`tunnel.Enable` spawns cloudflared and then waits out two budgets — 90s for the
quick-tunnel URL, 60s for the health probe — and it ran on `r.Context()`. A
browser that stopped waiting cancelled the enable mid-flight, leaving a live
connector behind:

```
ERR tunnel health check failed ... error=tunnel.WaitForHealth: context canceled
ERR request POST /api/tunnel/enable status=500 duration=47.43s
```

A second click inside that window hit the `spawnInProgress` guard and came back
as a 500, `a tunnel start is already in progress` — indistinguishable from a
crash in the dashboard — and repeated clicks earned Cloudflare's
`429 Tunnelstore request failed` when each spawned its own connector.

Enable now runs on a context detached from the request, so only
`/api/tunnel/disable` cancels a start. The in-flight rejection is a sentinel
answered as 409 with a retry hint. The status endpoint reports `reconnecting`,
and the dashboard disables Start/Restart while a start is running — the two
menu entries (Restart, Enable) had no `disabled` guard at all — and shows
"Tunnel start in progress..." instead of an error toast. A tunnel whose health
wait failed is killed rather than abandoned.

Verified: `go test ./internal/tunnel/ ./internal/handlers/dashboard/ -count=1`
green, `go vet` clean, svelte-check 0 errors.
