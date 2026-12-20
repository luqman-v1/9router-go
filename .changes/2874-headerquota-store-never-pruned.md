### fix(headerquota): prune stale snapshots from the capture cache

- The per-connection header-quota store now drops readings older than 7 days inside `Update` under its held lock, so ids of deleted connections drain with the next capture instead of living until restart (#2816).
