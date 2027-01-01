### docs(jailbreak): expose delivery controls and complete REST reference

- The preset editor now exposes `position` (default/system prepend, or append) and `mode` (system prompt or trailing chat turn), rejects `chat` with `append`, and sends both fields explicitly so partial updates preserve or clear them correctly.
- The resolver panel recognizes the `key-disabled`, `variant` and `empty-prompt` reasons; `docs/jailbreak.md` now documents placement/mode, key-scoped bindings, variants, precedence, disabled imports, auto-sync, GitHub settings and every jailbreak, sync and variant REST route with request/response shapes.
- Added delivery-coercion unit tests and a Chromium e2e test covering the preset editor controls, chat/append coercion, explicit PUT payloads and saved-value round trip.
