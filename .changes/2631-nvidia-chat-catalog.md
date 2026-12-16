### feat(nvidia): publish the seven chat ids upstream serves

Upstream parity: decolua/9router@5f925cf9.

- The NVIDIA NIM lane publishes the seven chat ids upstream lists on its registry — `nvidia/nemotron-3.5-lightning-30b-a3b`, `nvidia/nemotron-3.5-bolt-e4b`, `nvidia/nemotron-3-nano-omni-30b-a3b-reasoning`, `poolside/laguna-xs-2.1`, `meta/llama-guard-4-12b`, `nvidia/riva-translate-4b-instruct-v2`, `meta/llama-3.3-70b-instruct` — so they appear in `GET /v1/models` and in the dashboard model picker instead of being unroutable and unlisted.
- `ProviderModels["nvidia"]` holds the ids with upstream's exact spellings and the `web/src/lib/models.ts` "nvidia" block lists them, which is what the dashboard catalog parity gate requires; the capability rows already carried the windows (128000/8192 for the three nemotrons, 200000/32000 for laguna-xs, 128000/4096 for the rest), so nothing re-resolves.
- Verified red on `origin/main` for all seven ids and green on the branch with `go test ./internal/providers/`, plus `bun test src/lib/models` and the web catalog parity gate.