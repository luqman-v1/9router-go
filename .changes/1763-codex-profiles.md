### feat(cli-tools): Codex CLI model profiles

Upstream decolua/9router@0249464d parity: one `~/.codex/<name>.config.toml`
per model profile, selected with `codex -p <name>`.

- `GET /api/cli-tools/codex-profiles` lists the profiles (name, model,
  `codex -p <name>` command), excluding `config.toml`, sorted by name; a
  missing `~/.codex` answers an empty list.
- `POST` writes the exact upstream file (`# codex -p <name>`, `model`,
  `model_provider = "9router"`) atomically at mode 0600; `DELETE` removes it
  and answers 404 when it is absent.
- The name validation (`^[a-zA-Z0-9_-]+$`, ≤ 64, never `config`) doubles as
  the path-containment rule, and the model validation rejects the quote, CR
  and LF characters that would break the TOML string.

The dashboard card over this route (upstream's CodexToolCard half) follows as
its own PR with an e2e test per §6.H.
