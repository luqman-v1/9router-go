### fix(keys): a new key starts from a plain default, not a buyer preset

`Create Key` opened with the first buyer preset already selected, and the dialog
applied that preset after minting the row. Every ordinary key was therefore
issued the preset's resale policy — the allowlist `*/deepseek-chat`,
`*/gpt-5.5-mini`, `*/claude-sonnet*`, a spend cap and a 30-day expiry — without
the operator choosing anything.

That made a key for the operator's own active model unusable: `GET /v1/models`
is filtered by the calling key's allowlist (`filterModelsByAccess`) and dispatch
enforces the same list, so the key listed no models and every request for the
served model was refused with `This API key is not allowed to use model "…"`.
Neither symptom had anything to do with model health.

The dialog now offers an explicit **Plain key — no preset** choice and opens on
it. A plain key keeps the defaults `POST /api/keys` has always had: no
allowlist, no spend cap, no expiry, and the create flow skips the policy write
entirely. Presets still apply exactly when the operator selects one, and an
unknown preset id still degrades to the restricted default instead of silently
minting an unrestricted resale key.

Verified: `bun test src/components/keys/buyerKeyPresets.test.ts` (14 pass),
`bun test src scripts` (1147 pass), `bun run ratchet:svelte` (0 errors),
`bunx oxlint --deny-warnings` clean, and `bun test e2e/plainKeyDefault.test.ts`
passes with the fix and fails on the base by receiving the preset's three
patterns and a non-empty `expiresAt`.
