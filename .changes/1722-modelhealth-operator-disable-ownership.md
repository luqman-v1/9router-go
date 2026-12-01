### Fixed

- **Model health operator-disable ownership**: `Loop.disable` now leaves already-disabled models untouched instead of claiming `DisabledByScheduler` ownership, preventing auto-enable from turning back on models disabled by the operator.
