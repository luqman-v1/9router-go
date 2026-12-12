### fix(tokensaver): stop reporting REA no-op passes as changes

- `ApplyReaAllow` now tracks whether the safety-rule strip or the object-level REA injection changed the parsed request.
- A no-op pass returns the original bytes and `did=false`, instead of re-marshalling a body that already carries `REAAllowText`.
- Existing byte-level injectors still decide first-pass injection, and a strip-only change still returns the changed body.
- Regression coverage pins no-op `did=false` and byte-for-byte preservation across Claude, OpenAI chat/responses, and Gemini; the second-pass idempotence test now pins the no-op contract.