### fix(db): SetKVContext invalidates the KV-scope derived cache

- `SetKVContext` skipped the `invalidateKVScope` call every other kv writer
  (`SetKV`, `SetKVMany`, `DeleteKV`) performs, so a customModels write through
  it left the derived extra-body snapshot stale until the next write from
  another path or a restart. The jailbreak sync scope was its only caller,
  which kept the staleness dormant; the fix makes the context-correct API safe
  for the next caller.
