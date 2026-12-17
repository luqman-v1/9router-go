### feat(dashboard): add operator system-status summary

Pro-sourced operator behaviour: 9router-pro v0.5.109-pro.29 (`src/app/api/monitoring/route.js`). Not upstream parity.

- `GET /api/monitoring` answers one operator summary — host stats, entity counts, 7-day leaders, custom provider names, breaker and DB health — with a 5 s per-handler snapshot and `Cache-Control: no-store`. Payload discipline is names and numbers only: a key value, hash or token never enters the response.
- Free memory uses Linux MemAvailable (free + reclaimable cache) read from `/proc/meminfo`, because a plain "free" figure makes RAM look nearly full on any busy VPS. Non-Linux builds report the fields they can answer honestly (cores, platform, app uptime) and zero the rest.
- `fastest` reports the mean end-to-end latency per provider over the retained requestDetails ring — the same read the node-health table folds — preferring providers with at least five samples (Pro's reliability rule). Pro computed a 7-day p50; this repo keeps no per-provider p50, so the field is named `meanMs`.
- `mostUsedKey` omits Pro's `provider` field: the per-client-key usage rows carry no provider dimension.
- Pro's `__clearMonitoringCache` admin hook is not ported: this dashboard has no "Clear caches" action to wire it to.
- The Settings screen grows a read-only System Status card reading the same endpoint.
