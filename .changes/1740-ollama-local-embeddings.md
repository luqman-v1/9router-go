### feat(ollama-local): serve /v1/embeddings from the local daemon

Upstream decolua/9router@10cd6c08 parity: a local Ollama daemon now answers
`/v1/embeddings` alongside the Phonon TTS catalog this fork already serves.

- `ollama-local` gains the `embedding` service kind and the 97 embedding model
  ids from ollama.com/search?c=embedding across the 14 upstream families, all
  classified `embedding` so they stay out of the LLM list.
- The lane resolves the daemon's `/v1/embeddings` URL from any stored host
  spelling: trailing slashes, a trailing `/v1`, a trailing `/v1/embeddings` and
  the chat-completions default the lane resolves every host to are all
  normalized, so no saved host dials `/v1/v1/embeddings` or
  `/v1/embeddings/embeddings`.
- `dimensions` is forwarded only when it is a positive number; a non-positive or
  non-numeric value is dropped rather than rejected upstream.
- A keyless local connection no longer 401s on the JSON media lane: the
  local-by-design provider is dialed without an Authorization header (matching
  upstream, which sends Content-Type alone), and the request context is marked
  loopback-safe so the SSRF dial guard does not refuse it under
  `ALLOW_PRIVATE_NETWORKING=false` — the same marker the chat lane already
  sets for local-by-design providers.
- The existing phonon-family test now scopes itself to the phonon tags
  explicitly: the catalog carries a second family, and "every ollama-local
  model is TTS" stopped being a true contract. The per-model assertions are
  unchanged.

Verification: new unit tests cover the URL table, the dimensions gate, the
keyless-no-Authorization case and the catalog wiring; they fail to compile on
base (`undefined: buildOllamaEmbeddingsURL`). `TestTargetPrivate_RespectsAllowPrivateNetworking`
(media) and `TestLocalGatewayConnectionPermittedWithOptIn` (chat) fail
identically on a pristine origin/main worktree on this host (host resolver maps
names into 198.18.0.0/15).