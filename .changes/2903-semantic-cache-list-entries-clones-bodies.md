### fix(semanticcache): dashboard cache listing no longer clones every body

- List entry metadata through a new metadata-only `Store.EntryMetas()` path —
  `ListEntries` reads only key/model/counters/timestamps, but `Entries()` cloned
  every `ResponseBody` under the store lock, transiently allocating up to
  ~512 MB (1000 × 512 KiB) for one dashboard page. `Entries()` keeps its clone
  for the paths that read bodies.
- Pinned by `TestListEntriesUsesMetadataPathWithoutBodyClones` (an
  `Entries()` spy: RED on the pre-fix tree, GREEN here).
