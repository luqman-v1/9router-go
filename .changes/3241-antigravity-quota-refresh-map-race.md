### fix(chat): return cloned quota map from RefreshAntigravityQuota to prevent map race
- why: RefreshAntigravityQuota returned the live agQuotaCache map reference after unlocking agQuotaMu, allowing concurrent readers and BlockAntigravityModelUntil writers to race on the same map
- what: clone the cached map with maps.Clone while holding agQuotaMu on the coalesced wait, throttle hit, and fresh-write return paths; add isolation and concurrency regression test
- how verified: go test ./internal/handlers/chat -run 'TestRefreshAntigravityQuota|TestAntigravityQuota|TestBlockAntigravity' (pass), Windows and Linux go vet (pass), go test ./internal/changelogfrag (pass)
