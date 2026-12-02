### perf(tokensaver): gate the injection scan on body literals

`DetectInjection` runs on every request (the guard is on by default) and
paid a full body decode plus nine `(?i)` regexps over every message string
before it could conclude a clean body was clean — the same
decode-plus-walk shape #1737 measured at ~10.8% of gateway CPU.

- A per-pattern literal-group gate (`injectionGatePattern`) skips the walk
  when no pattern can match: a pattern only matches when the body carries
  one literal from every group of its entry. Pattern 4 is the reason the
  gate is per-group rather than one flat list — it needs a
  reveal/show/print/output verb AND a system-prompt object, and an ordinary
  "show me…" message must keep the fast path.
- Any body carrying a backslash byte takes the walk: JSON `\uXXXX` escapes
  decode to bytes the raw body does not contain, so a pure literal scan
  would under-approximate.
- The skip path returns the empty result the walk returns for those bodies;
  flagged bodies pay the gate first, then run the walk unchanged.

Measured (Legion5, go1.27.4, `-benchmem -count=5`): clean 460 B body
~103 µs / 2142 B / 38 allocs → ~5.9 µs / 480 B / 1 alloc; flagged body
+2.7 µs gate before the unchanged walk. `TestInjectionGateMatchesEveryPattern`
keeps the gate sound against every pattern, and the 14 existing
`DetectInjection_*` tests pass unchanged as the end-to-end proof.