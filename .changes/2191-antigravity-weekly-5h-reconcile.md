### fix(dashboard): preserve Antigravity weekly quota when 5h window is exhausted

`fetchAntigravityDashboardUsage` called `antigravityReconcileFamily` unconditionally
for every `*_weekly` key whenever all models in that family reported
`remainingFraction: 0`. That reconcile was intended only for tiers without a
separate 5h session bucket (Free Starter reporting `remainingFraction: 1` on
weekly when the whole family is exhausted), so on Pro/Ultra accounts that have
both `5h` and `weekly` buckets, exhausting the 5h window forced the weekly row
to `0%` even while weekly quota remained.

`quotas[key] = wq` now lands first, and `antigravityReconcileFamily` runs only
for families that have no corresponding `*_session` bucket in `weekly`.

| File | What changed |
|---|---|
| `internal/handlers/dashboard/usage_antigravity.go` | Guard `antigravityReconcileFamily` on `!hasBucket("*_session")` per family |
| `internal/handlers/dashboard/usage_antigravity_test.go` | Added `TestFetchAntigravityDashboardUsage_Exhausted5hPreservesWeekly` and `TestFetchAntigravityDashboardUsage_WeeklyOnlyStillReconcilesExhaustedFamily` |

Verification:

```
go vet ./internal/handlers/dashboard
go test -count=1 ./internal/handlers/dashboard -run "TestFetchAntigravityDashboard" -v
```
