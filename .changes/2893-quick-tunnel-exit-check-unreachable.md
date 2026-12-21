### 🐛 Tunnel: a dead quick tunnel fails fast instead of blocking 90 seconds

- A cloudflared quick tunnel that exits before assigning a URL (bad binary, edge refusal) used to hold the enable for the full 90 s budget: the process-exit check read `cmd.ProcessState`, which is only set by `Wait`, and the reaper goroutine that calls `Wait` started after the URL await had finished — so the exit branch could never fire.
- The reaper now starts before the URL await, so `Wait` runs concurrently with it: a connector that dies is detected by the 50 ms poll and the enable fails in under a second with the connector's own last output.
- PID bookkeeping is unchanged: the failed spawn still kills the child, clears its PID record and reports `exited before assigning a URL`.
- Verified with `TestQuickTunnelSpawnFailsFastOnDeadConnector`: a fake connector that exits immediately fails the spawn in 0.06 s (90 s before the fix).
