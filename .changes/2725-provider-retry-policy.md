### feat(proxy): configurable per-provider retry policy

- The transient-retry behaviour (how many extra attempts a 502/503/504 upstream gets, and how long to wait between them) is now configurable per provider instead of a compile-time constant: `providerOverrides.<provider>.retryPolicy` takes `attempts`, `delayMs`, `backoff` (per-attempt multiplier; >1 = exponential) and `jitter` (0..1 random spread around the computed wait). Competitor parity with LiteLLM's per-deployment `num_retries` / backoff / jitter.
- An unset field inherits the built-in policy dimension by dimension, so the unset policy is byte-identical to today's fixed delays (502: 3 @3s, 503: 3 @2s, 504: 2 @3s, no backoff, no jitter).
- The contract holds: 429 is still never retried here (it belongs to the account-fallback path), the retry statuses stay 502/503/504, and the seat attempt budget remains the hard bound — configured attempts cannot buy more time than the budget allows.
- Values are clamped on parse (attempts ≤ 10, delayMs ≤ 60000, backoff ≤ 10, jitter ≤ 1); the policy rides the request context to the send call the same way `seatBudgetMs` does, on both the account-fallback and combo-member paths.
