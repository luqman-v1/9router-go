### Proxy pools

- Relay deploy (Cloudflare worker template) now strips client-supplied forwarded/hop-by-hop headers (`DROP_HEADERS` + `cf-*`/`x-forwarded-*` prefix skips) before relaying, matching upstream decolua/9router@037ca8f97; previously the worker forwarded `request.headers` wholesale and deleted only three routing headers.
