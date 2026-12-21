### Fixed

- **acp**: `Start` no longer spawns a cancellation watcher when the context cannot fire. The agy warm pool spawns workers on `context.Background()`, whose `Done()` channel is nil, so the old unconditional watcher blocked forever and leaked one goroutine per spawned worker for the life of the process. The watcher now also exits when the client itself is closed. Verified with a goroutine-count regression test (#2922).
