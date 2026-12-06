### Fixed

- Fix swapped SQL bind arguments (`nowUTC()`, `id`) in `(*Repo).clearConnectionModelLocks` so provider-wide and global `ResetProviderHealth` calls update the matching connection row instead of silently affecting zero rows.
