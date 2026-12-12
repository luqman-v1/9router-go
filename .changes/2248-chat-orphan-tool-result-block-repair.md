### fix(chat): repair orphaned Anthropic tool_result blocks, not only whole tool messages

- Tool-pairing repair now rewrites whenever any orphaned tool result was dropped, including a `tool_result` block inside a surviving user message.
- Added a regression test that removes the orphan and keeps the sibling text block.
- Verified with the full chat suite.