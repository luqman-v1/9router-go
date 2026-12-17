### Keep restores in scope and preserve distinct safety snapshots

- Reject invalid selectors, incomplete selected collections and scoped rows without a nonblank string ID before taking a snapshot or clearing data. Prevent cross-provider writes. Missing scope retains the legacy full restore (decolua/9router@44e0aa4f). Explicit empty collections still clear selected data.
- Stage, sync and hard-link snapshots without overwriting previous backups. Block imports if a safety copy cannot be published or retained. Filesystems without hard links cannot use this path.
- Serialize each safety snapshot and restore through commit or rollback in one gateway process. Disposable SQLite and PostgreSQL 16 tests verify that a foreign connection ID rolls back the entire scoped restore. Filesystem tests cover repeated timestamps, interrupted writes and concurrent retention. These changes harden the local extensions from #2565 and #2566.
