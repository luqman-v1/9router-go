### Fixed

- Match jailbreak word keywords across punctuation and version spelling differences (for example `deepseekv4.1` against `deepseek-v4.1`) while keeping whole-token boundaries.
- Retire stale jailbreak ruleset snapshots when a write races a cache rebuild, and align resolver/explain results for empty-prompt bindings.
- Make a key-scoped binding that is switched off authoritative, so it no longer falls through to the global binding or keyword rules.
