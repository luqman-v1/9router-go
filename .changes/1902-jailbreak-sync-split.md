### refactor(dashboard): split the jailbreak sync worker from its identity rules, store adapter and handlers

`internal/handlers/dashboard/jailbreak_sync.go` was 771 LOC. The worker, the
preset-identity rules, the repository adapter and the three HTTP handlers share
only the public types:

| File | LOC | Domain |
|---|---:|---|
| `jailbreak_sync.go` | 404 | The worker: scope/key consts, `defaultJailbreakSyncSources`, `JailbreakSyncSource`, `JailbreakSyncResult`, `JailbreakSyncFile`, the `jailbreakSyncStore` interface, `jailbreakSync`, `JailbreakSyncInterval`, `NewJailbreakSync`, `ErrJailbreakSyncBusy`, `Run`, `JailbreakSyncOutcome`, `runOne`, `Start`, the `started`/`worker` vars, `syncWorker` |
| `jailbreak_sync_identity.go` | 115 | How a synced file becomes a preset id: `jailbreakSyncOrigin`, `jailbreakSyncPresetID`, `jailbreakSyncRepoSlug`, `jailbreakSyncPresetName`, `mergeSyncKeywords` |
| `jailbreak_sync_store.go` | 105 | `jailbreakSyncRepoStore` and its six methods (`ListSources`, `SaveSources`, `Presets`, `SavePreset`, `FetchFiles`, `FetchText`) |
| `jailbreak_sync_handlers.go` | 205 | `HandleListJailbreakSyncSources`, `HandleSaveJailbreakSyncSources`, `HandleRunJailbreakSync`, `StartJailbreakSync`, `syncStore`, `jailbreakGithubTokenKey`, `HandleGetJailbreakGithub`, `HandleSaveJailbreakGithubToken` |

No behavior, preset-id rule, keyword merge, or route change. Declaration set
36→36; the non-blank line multiset is identical apart from the three extra
`package`/`import` headers.

**Preset identity is its own file because it is the dangerous half.**
`jailbreakSyncPresetID` builds the key a synced preset is stored under; a
change there silently renames every preset the next sync touches, and
`mergeSyncKeywords` decides which keywords survive a re-sync. Keeping both in a
file with no HTTP and no goroutine means a change to what a preset *is* is a
review of 115 lines, not of a worker.

Refs #1516
