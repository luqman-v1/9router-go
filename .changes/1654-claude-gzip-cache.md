### Fixed
- Preserve JSON key order across turns when gzip is enabled for Claude requests. Regression tests compare the decompressed request with the canonical payload and check the uncompressed retry after a gzip refusal.
