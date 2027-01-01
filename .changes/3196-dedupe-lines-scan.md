### perf(tokensaver): deduplicate lines by index walk, not Split/Join
- why: Split + Join allocated a string per line before the run scan — ~28% of the compress path's allocation per the alloc profile
- what: in-place line-window scan emitting through one pre-sized Builder; whitespace-equal grouping uses `strings.TrimSpace` (Unicode, not ASCII) and keeps the original non-empty-head rule
- how verified: old algorithm kept as in-test reference, byte-equality asserted over fixed edges + 3000-case random corpus; standalone bench 2 allocs/op, compress bench −13% B/op same-session
