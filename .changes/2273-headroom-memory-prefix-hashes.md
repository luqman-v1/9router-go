### perf(headroom): hash every stored prefix length in one pass

- `MemoryStore.Lookup` now asks `prefixHashes` for the request-prefix hashes once instead of calling `PrefixHash` per stored entry.
- The helper walks the messages once, snapshots only the requested prefix lengths, and produces the same SHA-256 values as `PrefixHash(prefix[:n])`.
- A benchmark pins the long-request miss path that previously re-serialized the whole conversation for every stored prefix.