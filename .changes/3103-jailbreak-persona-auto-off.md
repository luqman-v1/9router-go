### Persona presets stay enabled across edits and syncs

- Editing a synced persona from the dashboard no longer drops fields the editor form never submits (`syncOrigin`, `syncPath`, `position`, `mode`, omitted `enabled`, arrangement and store-owned timestamps). Without `syncOrigin` the next sync pass treated the edited row as brand new and rewrote `enabled` to `nil`, switching the operator's armed persona off.
- `SaveJailbreakPresetContext` now looks up the target preset when preserving `createdAt`; editing a non-default preset previously read the default document's timestamp instead of its own.
- `GET /api/jailbreak/models` now treats the implicit `default` document as a valid binding target whenever the library has presets, so a model bound to the Default document is no longer deleted as orphaned while another preset exists.
- Regression coverage verifies the full chain: dashboard edit → sync pass keeps the explicit enabled state and sync ownership → binding resolves → the synced persona prompt reaches the outbound upstream request as the leading system prompt; plus per-preset `createdAt` preservation and default-binding listing.

Verified: `go test ./internal/db ./internal/handlers/dashboard ./internal/handlers/chat -count=1`; live gateway UI-shaped preset edit followed by `/api/jailbreak/sync/run` kept the persona enabled with `syncOrigin`/`syncPath` intact, and `/api/jailbreak/preview` returned the persona prompt as the first system message.
