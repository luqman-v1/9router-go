### fix(codex): strip tool-schema patterns using lookaround

Upstream parity: decolua/9router@1eca47b4 (v0.5.131, upstream #6040).

- Codex's schema engine rejects lookahead/lookbehind `pattern` constraints with a 400 on every account. The Codex dispatch strips carried only the Unicode-property-escape form, so a lookaround was not covered by the chat-lane normalization.
- `StripCodexUnsupportedPatterns` now also drops patterns whose scan finds an unescaped `(?` group followed by `<`, `=` or `!`; a backslash skips the next byte and a character class swallows the group opener, exactly as upstream's `hasLookaround`.
- Upstream's case table is pinned: lookahead/lookbehind/negative-lookbehind stripped; `^\(?=literal$`, `^[(?=!<]+$` and `^(?:abc|def)$` pass through.
- Verified red on base (`pattern "^(?<!a)[a-z]+$" must be stripped`) and green on branch with the executor suite.
