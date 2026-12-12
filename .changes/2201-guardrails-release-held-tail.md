### fix(guardrails): release the masked response's held tail

- `Masking` wrapped the response in a `RestoreWriter` whose `Close` was never called, so bytes held as a partial placeholder disappeared when the handler returned.
- The middleware now closes the writer it owns, releasing the tail after normal completion and after a handler error.
- Verified with a middleware regression test: a response ending in `data: value {{not-a-placeholder` now reaches the client whole.