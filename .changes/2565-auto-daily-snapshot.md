### feat(backup): automatic daily DB snapshot with safety snapshot on import

- A scheduled daily snapshot keeps the dashboard backup directory bounded by a retention count, so the newest restorable state always exists before a manual backup is taken.
- Every database import first writes a safety snapshot: a payload that turns out wrong leaves the pre-import state recoverable. An unwritable snapshots directory refuses the import instead of importing without one.
