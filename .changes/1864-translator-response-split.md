### refactor(translator): split response usage parsing from the Claude stream translator

`internal/translator/response.go` was 1243 LOC. The usage parsers and the
content extractors serve every protocol, while the rest is the OpenAI→Claude
response and stream translator. Split along that line:

- `response.go` (874) — the translator: `TranslateOpenAIToClaude`,
  the stream entry points (`TranslateOpenAIToClaudeStream*`),
  `EnsureStreamClosed`, the Claude block/terminal helpers, and the DSML
  flush/split path.
- `response_usage.go` (308) — usage: `CachedTokensFromJSON`,
  `ResolveTokensCounts`, `NormalizeClaudeUsage`, `ParseClaudeUsage`,
  `ParseResponseUsage`, `AccumulateClaudeStreamUsage`, `ParseOllamaUsage`.
- `response_content.go` (86) — `UnwrapClineEnvelope`, `extractContentParts`,
  `extractThinkingText`, `deltaContentString`.

No behavior or signature change. Declaration set 27→27; the non-blank line
multiset differs only by the extra `package`/`import` headers. The DSML
streaming state stays with the translator that owns it.

Refs #1516
