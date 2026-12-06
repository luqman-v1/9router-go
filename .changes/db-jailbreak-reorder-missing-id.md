### Fixed

- Skip missing or deleted jailbreak preset IDs in `(*Repo).ReorderJailbreakPresets` via `lookupJailbreakDocByKey` instead of saving an empty `JailbreakDoc` that overwrites the `"default"` preset.
