### perf(dashboard): status-only connection writes and quota eligibility

- `PUT /api/connections/:id` with only `isActive` no longer fetches and opens the credential first; a missing id returns 404 from `RowsAffected`. Slice 1 of splitting #3154 under the sanitation law.
- `GET /api/connections` rows now carry `usageEligible`, computed with the existing server-side eligibility check, so the dashboard can stop issuing quota reads that will be rejected.
