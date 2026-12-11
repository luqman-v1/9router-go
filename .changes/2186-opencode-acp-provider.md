### feat(providers): add the OpenCode CLI (ACP) provider

`opencode-acp` serves OpenAI Chat Completions through the official OpenCode CLI
over the Agent Client Protocol, alongside the existing `opencode`,
`opencode-go` and `opencode-zen` HTTP lanes. It is a separate provider with
its own id, alias (`ocacp`), catalogue and credentials — no cross-provider
aliasing and no shared transport.

- The CLI is spawned per turn in an isolated home (`opencodeHome` on the
  connection's `providerSpecificData`), so the gateway's state never mixes
  with the operator's own OpenCode state. `opencodePath` overrides the binary;
  `OPENCODE_PATH` and `PATH` are the fallbacks.
- The gateway's configuration is merged into the operator's own
  `opencode.json`, never over it: their providers, default model, agents and
  MCP servers survive a turn.
- The agent runs confined except for the tools the request declared, which
  are published to it over a loopback MCP server. A coding agent with shell
  and filesystem access cannot reach the host behind the gateway. The
  confinement is agent-scoped (`agents.9router-gateway`, selected via
  `default_agent` in the turn home) with every host-reaching tool denied by
  name: a blanket `*` deny also blocks the reads opencode 2.5.1 performs
  while resolving the signed-in connection, and the turn then falls back to
  the shared anonymous key whose free-tier bucket exhausts first. So the
  free tier works with no API key configured, exactly like running the CLI
  directly; an exhausted per-egress bucket is classified and walked to the
  connection's next proxy-pool egress instead. The operator's own MCP
  servers likewise do not travel into a turn copy (they stay in the
  operator's file): the confined agent's deny-by-name list cannot cover
  MCP tool actions, and live testing showed the model running a shell
  command through an operator MCP process tool despite the deny. Only the
  gateway's own tool bridge is published into a turn.
- The model catalogue is the CLI's own: it publishes the models the signed-in
  account may run in `session/new`, and a model outside it fails loudly
  instead of being silently served as the session's default.
- The ACP transport (the JSON-RPC client, the session/update parsing, the
  prompt folding and the loopback MCP server) is now shared with the
  `agy-acp` provider in `internal/acp`, so there is one implementation of the
  protocol rather than two.
- Context windows come from models.dev's per-gateway `opencode` entry and the
  zen feed, which agree; they are pinned per model so the free tier's smaller
  windows are published rather than the pattern table's guess.
