### OpenCode ACP confinement

- The ACP worker's confined agent now denies `read` universally instead of
  by path, removing the tool from dispatch entirely. A universal deny is a
  stronger guarantee than filtering individual resources by name.
- The gateway's configuration now also reaches the CLI through
  `OPENCODE_CONFIG_CONTENT`, which loads above global and project
  configuration, so a project-level `opencode.json` cannot restore a tool
  the gateway denied.
- The turn now also disables CLI features that reach state outside the
  turn, in the highest-priority configuration document, so a project
  config cannot turn them back on.
- Only the gateway's own keys travel through the environment variable, so
  a large operator configuration cannot exceed the process environment's
  per-variable limit. Project configuration discovery is disabled for the
  turn, because the CLI merges MCP servers across documents instead of
  letting a higher-priority document remove one.
