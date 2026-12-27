### fix(mcodelease): reject path traversal in the MiniMax data-dir override

- `resolveAbsolute` refuses a `dataDir` containing `..`, so the `?data_dir=` lease-status override cannot reach a capability file outside the directory it names. Clears CodeQL `go/path-injection` alert #102.
