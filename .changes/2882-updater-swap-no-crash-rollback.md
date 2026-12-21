### fix(updater): restore active binary after an interrupted swap

- Add `updater.RecoverInterruptedSwap()`, called at the top of `PerformSelfUpdate` before any download: when a crash interrupted the self-update between moving the running binary aside and renaming the new image in, the only good copy sits at `execPath.old` and is renamed back to `execPath`.
- Also remove a stale `execPath.new` staging image left by the same crash window.
- Verified with `TestRecoverInterruptedSwap_RestoresBinaryAfterCrash` (binary restored, `.old`/`.new` gone) and `TestRecoverInterruptedSwap_NoOpWhenBinaryPresent` (binary untouched when present).
