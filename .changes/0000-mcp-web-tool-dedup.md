### fix(translator): dedup MCP web tools for Claude clients

- Port decolua/9router `open-sse/utils/toolDeduper.js` `DEDUP_RULES` (master
  `5ae63d228`, release commit "# v0.5.123 (2026-11-22)"): when the calling
  client speaks Claude (`/v1/messages`, stamped on the request context as
  `translator.ClientFormatClaude`) and declares an Exa, Tavily or BrowserMCP
  tool, the built-in web tools it supersedes (`WebSearch`, `WebFetch`,
  `mcp__workspace__web_fetch`, `mcp__Claude_in_Chrome__*`) are stripped before
  dispatch, so strict Claude-compatible upstreams no longer reject the duplicate
  capability.
- The gate is the client's wire format, not the translated body shape: a combo
  can leave a `/v1/messages` caller on an OpenAI-shaped body by the time a later
  member is tried. Non-Claude clients and bodies without an MCP trigger are
  returned byte-for-byte, so the hot path does not re-marshal.
- A tool an explicit `tool_choice` forces is never stripped, and a
  `tool_reference` naming a stripped tool is replaced inside `tool_result`
  content (a placeholder note when nothing remains), preserving policy and tool
  permissions.
- Upstream parity: decolua/9router master `5ae63d228`
  (`open-sse/utils/toolDeduper.js` DEDUP_RULES). Verified merged: the commit is
  an ancestor of upstream `master` (compare `5ae63d228...master`: behind_by 0)
  and its tree's `toolDeduper.js` matches the file on `master`.