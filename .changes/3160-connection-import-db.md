### feat(db): transactional connection import layer

- Adds the `ConnectionImport` transaction layer from #3154: writer lock before the duplicate snapshot (`BEGIN IMMEDIATE` on SQLite, `LOCK TABLE ... SHARE ROW EXCLUSIVE` on PostgreSQL), sealed-before-insert rows, and a savepoint per row so one rejected row cannot poison the batch. The bulk endpoint and its PostgreSQL-backed test follow in the next slice.
