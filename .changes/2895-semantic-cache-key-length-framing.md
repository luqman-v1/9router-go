### fix(semanticcache): cache-key segments are length-framed

- `BuildCacheKey` now length-prefixes every variable-length segment
  (`label:len:bytes`) via `writeFramed` — role, content, reasoning,
  tool_call_id, block payloads, session/namespace/model/steer — so content
  that contains `user:` or newline splicing can no longer make one message
  hash as two.
- Historical keys change: existing semantic-cache entries go cold once at
  deploy (one round of misses), then repopulate.
- Pinned by `TestBuildCacheKey_FramesVariableLengthSegments` (RED on the
  pre-fix tree, GREEN here).
