### fix(db): bound the audit retention delete into chunks

- The hourly audit sweep used one unbounded DELETE and held the write lock for every expired row.
- It now deletes in bounded `retentionChunkSize` chunks with context checks, matching the usage and request-details retention passes.
- Verified with a multi-chunk regression test that removes every expired row and preserves the deleted count.