### fix(tunnel): register the origin-repair route on the production router

- `POST /api/tunnel/repair-origin` was registered only in `dashboard.RegisterRoutes`, which `SetupServerRouter` does not mount, so the route answered `404 page not found` on every gateway while the handler's unit tests stayed green.
- The registration now lives in the tunnel group beside the other `/api/tunnel/*` routes; `TestSetupServerRouter_TunnelRepairOriginIsLive` pins it on the router the server actually mounts.