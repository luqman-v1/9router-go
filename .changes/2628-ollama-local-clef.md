### feat(ollama-local): publish the local System One ids

Upstream parity: decolua/9router@5f925cf9.

- The ollama-local registry serves `clef` and `clef-flash` as kind systemone; this lane carried only the phonon TTS and embedding ids, so the local System One models were unreachable.
- Both ids are classified `systemone` (the classification the Cloudflare lane already uses for its clef family), so `/v1/models` lists them and the chat pickers skip them.
- Upstream publishes no window for either id, so the floor resolution stands — no invented number (§3.E).
- Verified red on base (catalog + kind assertions) and green on branch.
