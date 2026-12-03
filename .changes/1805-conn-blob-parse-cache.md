### Performance

**The connection selector decodes the same JSON blob once, not five times per request** (Closes #1804): five package-level helpers (cooldown, reauth, ignore-rate-limit, OAuth lock, account lock) each paid their own `json.Unmarshal` of a connection's `data` blob on every request — 16.5MB of the request path (8.17%, 3rd largest site) in the measured rig, growing with the number of connections. `parseConnData` now memoizes the decode in a bounded RWMutex cache keyed on the blob's bytes, the same pattern the settings row already used.
- Paired rig runs, same seed: `parseConnData` 16.50MB → out of the top 200, `reflect.mapassign_faststr0` 20.01MB → ~6MB, request-path profile total ~199MB → ~169MB. The rig's ±10% run-to-run spread is why the allocation profile and the tests carry the claim (RPS on that pair was 996 → 1101, not claimed as a result).
- Keyed on content, so a row rewrite re-parses on the next read and never serves a stale field: `TestParseConnDataIsKeyedOnContent`.
- Read-only by contract: every caller reads (the writers use SQL's `json_set`), and the five hot readers are pinned against one blob by `TestConnectionFieldReadersSeeTheBlobValues`.
- RED proof on base: `TestParseConnDataDecodesTheBlobOnce` fails (>2 allocations per call against a repeated blob); GREEN here at ≤2.
- Local suite: 77 packages ok, 3 failures — this host's catalogued environmental set (port-20130 daemon, host resolver), each reproduced on a pristine base worktree.
