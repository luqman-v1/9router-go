### 🗑️ web: dead Runtime Storage backup buttons removed

- The Runtime Storage card in the (currently unrendered) `SettingsView.svelte` shipped **Download Backup** / **Import Backup** buttons with no click handler and no backup endpoint reachable from the component — clicking them did nothing. Both buttons and their now-unused `Download`/`Upload` icons are deleted rather than stubbed (issue #2847).
- The settings page an operator actually sees (`ProfileSettingsView.svelte`) already wires a real backup flow (`GET /api/settings/database` behind a password confirmation); a new e2e pins that path end to end — click Download Backup, authorize, and a `9router-backup-*.json` download is produced.
