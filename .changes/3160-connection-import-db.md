### feat(db): transactional connection import layer

- Adds the `ConnectionImport` transaction layer from #3154: writer lock before the duplicate snapshot (`BEGIN IMMEDIATE` on SQLite, `LOCK TABLE ... SHARE ROW EXCLUSIVE` on PostgreSQL), sealed-before-insert rows, and a savepoint per row so one rejected row cannot poison the batch. A direct SQLite/PostgreSQL differential test covers the layer here; the bulk endpoint follows in the next slice.
