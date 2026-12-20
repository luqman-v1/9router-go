### perf(grok): hoist inline scorer regexps to package vars

- `grokToolScore` compiled up to 9 regexps inline on every call — once per
  declared tool per request — and `grokNormalizeLike`/`grokWantsURLFetch`
  compiled one more each per call.
- All patterns now live as package vars next to the existing `grokMetaToolRE`
  block; `https?://` became `strings.Contains` on the two schemes. Patterns are
  byte-identical; no behavior change.
- Classification pinned by a golden fixture recorded from pristine main:
  per-tool scores for 4 intents over a 10-tool set, per-intent picks and every
  classifier verdict unchanged; allocations per scoring pass dropped
  695 → 41.
