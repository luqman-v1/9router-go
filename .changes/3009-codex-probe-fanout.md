### perf(chat): bound the all-parked Codex quota probe with one overall deadline

- The all-parked Codex quota probe (`probeCodexQuotaUnblocks`, reached from the connection filter before rotation) used to spend one sequential live wham/usage round trip per parked account on the request thread — up to `N*15s` per request against a slow or unreachable wham endpoint. The probe now fans the fetches out concurrently under one 4s overall deadline (capped at the caller's remaining budget), then re-filters; a released row still unblocks the rotation and probe errors still leave blocks alone (#2947).
- The 30s `MinCodexQuotaRefreshInterval` throttle is unchanged, so only the first request per window pays the fan-out.
