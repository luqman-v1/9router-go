### fix(claude): keep CC native tool names unsuffixed when cloaking

Upstream parity: decolua/9router@82d298f2.

- A client tool already named like a Claude Code native tool (`Bash`, `Read`, `Edit`, ...) keeps its own name on an OAuth-cloaked Claude request instead of gaining the `_ide` suffix, and the decoy repeating that name is dropped so `tools[]` carries no duplicate name.
- The response lane no longer reads such a name as an injected decoy: a `tool_use` the model answers in a client-declared native name reaches the client intact instead of being rewritten into `[Tool Bash is unavailable]` with its `name`, `id` and `input` deleted. Decoys the client does not declare still surface as unavailable.
- Verified red on `origin/main` for the response half and green on the branch, plus the full `internal/handlers/chat` and `-tags=integration ./internal/integration/` suites.