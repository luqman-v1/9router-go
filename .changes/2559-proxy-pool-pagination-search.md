### feat(proxy-pools): server-side pagination + name search

- `GET /api/proxy-pools` accepts `page`, `pageSize` and `name`. Ported as operator behaviour from **9router-pro `v0.5.109-pro.11`** (pool list pages server-side instead of one multi-MB dump); not upstream parity — the Next.js route has no such filter.
- `name` is a case-insensitive substring match applied before paging, so `total`/`totalPages` describe the filtered set; `pageSize` accepts the offered 10/20/50 and anything else falls back to 20, a malformed `page` reads as page 1 — the list page never 400s over a pagination typo.
- Backward compatible: with neither `page` nor `pageSize` the response is the historical unpaged dump and carries no `pagination` block. `includeUsage` still decorates whatever page it is given.