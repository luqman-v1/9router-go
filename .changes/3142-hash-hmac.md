### fix(chat): key the in-memory resilience and session-affinity hashes with HMAC-SHA256

- `resilienceAccountKey` and `hashSessionID` now take HMAC-SHA256 under a process-local random key instead of an unkeyed `sha256.Sum256` of the credential; both consumers are in-memory per-process state. Clears CodeQL `go/weak-sensitive-data-hashing` alerts #12 and #163.
