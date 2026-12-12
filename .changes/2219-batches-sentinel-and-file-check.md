### fix(batches): use a cancel sentinel and validate input_file_id

- `CancelBatch` now wraps an exported `db.ErrBatchNotFound`, and the handler answers 404 with `errors.Is` instead of comparing error strings.
- Creating a batch validates that `input_file_id` names an existing file and answers 400 for a missing file.
- Verified with a sentinel test and a handler test; the full batches suite is green.