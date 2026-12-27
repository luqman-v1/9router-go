### Fixed

- Plaintext `thinkingCache` payloads that contain `|` no longer look like a sealed `wrapped|ciphertext` value, so Claude/Codex replay rows saved without a vault (or before a vault was attached) are loaded verbatim instead of being silently dropped.
