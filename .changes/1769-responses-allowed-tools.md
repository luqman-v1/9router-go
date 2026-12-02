### Fixed

- **Responses `allowed_tools` filters declared tools** (`internal/translator/responses_allowed_tools.go`): a Responses `tool_choice` of `{type:"allowed_tools", mode, tools}` now narrows the declared `tools` to the admitted subset at the Responses→Chat translation seam and maps the choice onto Chat values (`none`→`none`, `any`/`required`→`required`, else→`auto`). Fails closed with HTTP 4xx (`ErrInvalidToolChoice`) when the filter admits no declared tool — empty `tools` list, undeclared name, or unknown mode — so the provider is never contacted. An absent `tool_choice` is unchanged. Ported from CLIProxyAPI `7075ec9eedad1fc5c3a77e84fc2cf7792df10070` (MIT).

Closes #1768
