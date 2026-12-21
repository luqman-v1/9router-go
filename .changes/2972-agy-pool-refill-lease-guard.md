### Fixed

- **agy-acp**: the warm pool's background `session/new` refill now claims its worker for the handshake, so `acquire()` can no longer lease a worker with an RPC in flight and interleave a turn's `session/prompt` with the open `session/new` on the same one-prompt-at-a-time connection. Refilling workers are also spared by idle eviction. Verified with a gated-stub `-race` regression test (#2930).
