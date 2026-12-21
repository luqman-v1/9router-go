### perf(providers): bound capsCache like its sibling tokenLimitsCache

- `capsCache` now resets wholesale at 20000 entries, the same guard `tokenLimitsCache` already keeps: the cache is keyed by provider+model strings from client-controlled request paths, so a scanner sending distinct model ids no longer grows it without bound for the process lifetime (#2956).
- All four capsCache store sites (main resolution path plus the three command-code short-circuits) go through the new `storeCapsCache` helper.
