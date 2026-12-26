### Thinking replay

- Claude signed thinking turns and Codex reasoning owner records now persist to a new AES-256-GCM-encrypted `thinkingCache` table (7-day TTL, 10k-row/32 MB caps, payloads sealed with the credential-vault DEK machinery), so replay survives a gateway restart instead of silently dropping every signed turn; the in-memory store stays the hot cache with write-through / load-through.
- Adds the minimal Codex reasoning capture store with `canKeep` semantics (gAAAA envelope check, Grok item-id exclusion, owner match), ported from upstream decolua/9router 2156c9898.
