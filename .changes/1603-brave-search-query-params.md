### fix(media): send Brave search params in the query string, not the body

Brave's `/res/v1/web/search` is a GET that reads `q`, `count`, `country` and
`search_lang` from the query string and takes no body. The gateway forwarded
the JSON body it builds for POST-style providers, so every `/v1/search` call
to `brave-search` was refused by Brave with `422` and "missing required
parameter q" (#1561).

Both forward paths now map the search body onto those parameters — the
single-provider connection path (`tryMediaForwardConn`) and the combo path
(`forwardMediaRequest`) — mirroring the upstream `buildBraveRequest` builder:

- `query` (falling back to `prompt`) → `q`
- `max_results` → `count`, defaulting to 5 and capped at 20 like upstream's
  `defaultMaxResults` / `maxMaxResults`
- `country` → `country`, `language` → `search_lang`
- `search_type: "news"` → the `/news/search` endpoint

The body is dropped for this lane, and the guard is narrow: exact canonical
provider id `brave-search`, `endpoint == "/v1/search"`, and
`providerCfg.SearchMethod == "GET"`. Response handling is unchanged — the
payload still streams back untouched.