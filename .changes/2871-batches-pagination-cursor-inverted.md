### fix(db): walk batch list pages downward past the cursor

- Filter the `ListBatches` continuation cursor with `id < ?` instead of `id > ?`: the list is ordered `created_at DESC` and `after` is the last id of the previous page, so `id > ?` returned exactly the rows the client had already seen and a page walk never reached older batches.
- Order by `created_at DESC, id DESC` so batches created in the same second tie deterministically and the corrected cursor cannot skip a row.
- Verified with `TestListBatchesPaginationWalksEveryPage` (5 batches, pages of 2, all 5 returned exactly once in newest-first order; fails on base with `walk position 0 = batch_…_1, want batch_…_5`).
