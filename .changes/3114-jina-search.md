### Search

- jina-reader is now a web-search provider: `/v1/search` maps to `s.jina.ai` (query in path, `num` cap 20, `site=` repeats, `type=news`, `gl`/`hl`, `X-Respond-With: no-content`) instead of an unusable POST forward (upstream decolua/9router@132c3b417 parity).
