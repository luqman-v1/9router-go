### fix(dashboard): route-explain fixture applies additive columns

- Test-only regression repair on main: after #2741 (usageHistory.tags additive column) merged with #2709 (route-explain), the hand-rolled usageHistory fixture in `route_explain_test.go` lagged the shared `WriteUsageBundle` write path and the dashboard package failed `TestHandleRouteDecision*` with "table usageHistory has no column named tags".
- The fixture now calls the repo's own `EnsureAdditiveColumns` after its historical-shape creates, so every future additive column is picked up instead of re-coupling the fixture to each one.
- Verified red on origin/main tip `2119a5c0e` (three `TestHandleRouteDecision*` failures, exact SQL error above) and green after the patch (`ok 9router/proxy/internal/handlers/dashboard 0.288s`). No runtime path touched.
