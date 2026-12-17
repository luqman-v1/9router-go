### Fixed

- Prevent simultaneous account-ban failures from losing escalation by retrying a guarded update against the observed connection data. The existing cooldown ladder and distinct-failure semantics are unchanged.
