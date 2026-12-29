### feat(dashboard): bulk connection import endpoint

- New authenticated `POST /api/connections/bulk`: 1 to 100 plain API-key connections per request, 1 MiB cap, unknown fields rejected, one transaction with sealed credentials, duplicate checks and per-row results. Providers whose form needs more than a name and a key are refused. Split from #3154, with a PostgreSQL-backed endpoint test registered in pg-smoke.
