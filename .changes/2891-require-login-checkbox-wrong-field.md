### 🏷️ web: "Require Login" checkbox renamed to "Require API Key"

- In `SettingsView.svelte` the checkbox labelled **"Require Login"** bound `formData.requireApiKey` — the field that governs `/v1` Bearer enforcement, not dashboard login — so the label and the field it wrote disagreed by construction (issue #2848). The visible label is now **"Require API Key"**, matching the paragraph below it, and the checkbox sits inside a real `<label>` so its accessible name names the field it flips. The auth flow is untouched.
- The live settings page (`ProfileSettingsView.svelte`) already carries a correctly-bound "Require a password" toggle writing `requireLogin`; the fixed component is currently unrendered, so this keeps it self-consistent rather than changing any operator-visible behavior today.
