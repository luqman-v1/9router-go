# 3006 — perf(chat): hoist loop-invariant capacity-adapter body trim above the connection walk

`adapterTrimmedBody` is a pure function of (body, entry, adapterModels) — a full
decode + history walk + re-marshal — but ran once per connection attempt inside
the combo fallback walk, so an adapter member exhausting its ten-account walk
paid ten redundant trim passes on a 1-2 MB agent body. It is hoisted above the
connAttempt loop; the per-attempt unmarshal stays (applyJailbreak mutates the
decoded map, so a fresh parse per attempt is load-bearing).

Found in a round-2 origin/main audit (c5a0a6ed1).
