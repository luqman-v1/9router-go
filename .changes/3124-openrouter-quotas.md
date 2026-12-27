### Dashboard

- OpenRouter connections fetch live quotas: `GET /api/v1/key` limits plus the `/api/v1/credits` USD balance on paid tiers, through the connection's proxy (upstream decolua/9router@0f4689cdf parity). Rows: Credits, Budget, Free requests (resets next UTC midnight).
