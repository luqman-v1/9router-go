### CLI tools: resolve a missing API key instead of writing a placeholder

- The nine CLI-tool settings routes wrote `""` (or the literal placeholder
  `sk_9router` when an old client sent it) when the dashboard form had no key to
  send — the form cannot read a stored `Authorization` header back. On a
  deployment with `requireApiKey=true` every CLI request then failed with
  `401 Invalid API key` (decolua/9router#4399).
- `internal/handlers/media/cli_api_key.go` ports upstream's `resolveApiKey.js`
  (decolua/9router@06eda8b08): the caller's key, then the previously stored
  one, then the first active dashboard key, then `""` — a deployment without
  `requireApiKey` works with no key at all. The placeholder is never written,
  and the resolved key is only handed to the config write: never logged, never
  echoed in a response.
- Pi already had this fallback inline (`pi_settings.go`); it now shares the same
  helper, so the two paths cannot disagree. The other eight adapters get it
  through `CLIToolHandler`, which takes the dashboard repo.
- Verified with `internal/handlers/media` tests covering every adapter shape
  (JSON, JSONC, TOML, YAML), the placeholder-in / placeholder-out cases, the
  stored-key precedence, and a deployment with no dashboard key at all.
