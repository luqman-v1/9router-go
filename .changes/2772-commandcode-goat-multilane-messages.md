### Fixed

- **Command Code GOAT** — Route multi-lane models declaring `FormatClaude` (such as `deepseek/deepseek-v4.1-flash`) directly to `/provider/v1/messages` for Claude Clients, forward `anthropic-version` and `anthropic-beta`, derive a deterministic `CommandCode-Session-Id` fallback when missing, and guard streaming responses with `StallReader`.
