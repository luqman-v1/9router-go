### fix(translate): compute slice/map capacity hints in 64-bit arithmetic

- The 23 `make` capacity hints that add `len()` values (translator, tokensaver, providers, proxy, headroom, guardrails, clientconfig) now add them as `int64`, removing the overflow-prone arithmetic. Clears all 28 `go/allocation-size-overflow` CodeQL alerts.
