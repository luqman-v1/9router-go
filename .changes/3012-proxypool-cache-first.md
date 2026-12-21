### Proxy pool cache hits no longer read the row

`GetProxyPool` is on the request forwarding path, but it read and parsed the
`proxyPools` row before checking its cache, so every proxied request paid a
wasted row read plus a JSON decode on a cache hit. The cache check now runs
first; every write path already deletes the cache entry, so a hit can never be
stale, and a written or deleted pool still forces exactly one fresh query
(pinned by a counting-driver test).
