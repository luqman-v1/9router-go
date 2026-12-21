### fix(db): invalidate KV scope on SetKVContext writes

- `SetKVContext` skipped the `r.invalidateKVScope(scope)` call that `SetKV`, `SetKVMany`, and `DeleteKV` already make, so a custom-model row written through the context-aware setter left the cached extra-body snapshot serving the old value until another write or a restart.
- It now invalidates the scope like its siblings, and `TestSetKVContextInvalidatesCustomModelExtraBodyCache` pins the seeded 0.5 → `SetKVContext` update 0.9 → read 0.9 sequence (RED on base, GREEN with the fix).
