### fix(media,chat): bound the upstream body reads that never got a cap
- why: seven lanes `io.ReadAll` an upstream response whole — a hostile or buggy upstream balloons RSS before any status check; #2954 capped only the STT lane
- what: `io.LimitReader(cap+1)` plus an over-cap error at each site; per-lane ceilings (4MB JSON, 10MB search, 32MB audio)
- how verified: the live-catalog test drives the real doer against a 5MB stub (typed error, normal body unchanged); media + chat suites green
