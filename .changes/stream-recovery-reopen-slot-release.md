### Fixed

- Release the truncated stream's resilience account slot before re-admitting a stream-recovery reopen so MaxConcurrency: 1 streams do not self-deadlock on recovery (#2995 + #3000 follow-up).
