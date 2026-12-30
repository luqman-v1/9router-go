### fix(proxy): close the response bodies transient retries discard
- why: a non-2xx travels as `(resp, *UpstreamError)` with the body attached, so every 502/503/504 retry and every client-gone abandonment leaked one pooled-transport connection until GC
- what: close the discarded body before the next attempt and on the abandonment return in `retryTransientUpstream`; the returned-error contract is unchanged
- how verified: counting-body unit tests — red on main (`closed = 0`), green after (`closed = 2`; abandonment `closed = 1`)
