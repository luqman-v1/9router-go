### chore: remove the dead code the unused/ineffassign baseline names
- why: 29 orphaned symbols and 5 dead assignments the ratchet has been carrying; subtraction is the sanitation law's first move
- what: deletion only — funcs, types, consts, vars, their orphaned imports, and two dead writes rewritten to the behavior they actually had; the `region` struct field left alone (constructor-populated, contract change)
- how verified: `grep -w` per symbol before deletion; unused+ineffassign 0 in non-test files after; nine touched packages' suites green
