### fix(proxy): a client-gone retry must not surface as an upstream failure
- why: the abandonment branch returned the 503 `*UpstreamError`, which the fallback loop classifies and parks the account for — a cooldown the next caller inherits for a request whose client is gone
- what: return the cancellation (`waitErr`) from the abandonment branch; the error then rides the fallback loop's transport-failure lane, which writes no lock
- how verified: unit test red on main (`error = upstream returned 503, want context.Canceled`), green after; served-retry path pinned unchanged
