### fix(autoping): default Codex ping to gpt-6-luna and allow a configured ping model
- Codex auto-ping now defaults to `gpt-6-luna` ($0.10/$0.50 per 1M tokens) instead of `gpt-5.6-terra`, which ChatGPT accounts reject with 400 `model_not_found`.
- `codexAutoPing` / `claudeAutoPing` / `commandcode-goatAutoPing` settings gain an optional `model` field, editable from the Auto-ping settings modal; empty uses the provider default.
- Probe pings bypass the Codex account `enabledModels` allowlist so a configured ping model outside the account's list still reaches upstream.
