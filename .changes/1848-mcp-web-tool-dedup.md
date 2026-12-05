### fix(translator): dedup MCP web tools for Claude clients

- Port decolua `open-sse/utils/toolDeduper.js` `DEDUP_RULES` (master
  `5ae63d228`): when a Claude client declares an Exa, Tavily or BrowserMCP
  tool, the built-in web tools it supersedes (`WebSearch`, `WebFetch`,
  `mcp__workspace__web_fetch`, `mcp__Claude_in_Chrome__*`) are stripped
  before dispatch.
- The gate is the calling client's wire format (`translator.ClientFormatClaude`,
  set by `/v1/messages`), not the translated body shape: a combo can leave
  an OpenAI-shaped body by the time a later member is tried.
- A `tool_reference` naming a stripped tool is replaced inside `tool_result`
  content (placeholder text when nothing remains), so strict Claude-compatible
  upstreams do not reject the request. Policy and tool permissions are
  preserved: only the superseded built-in is removed.
- Non-Claude clients and bodies without an MCP trigger are returned
  byte-for-byte.
- Verified: `go test -race ./internal/translator/ -run TestDedupeToolsClaudeMCP`,
  `go vet`, `gofmt`, `git diff --check`.
