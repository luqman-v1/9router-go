### Fixed

- **Background OAuth refresh race**: `refreshBackgroundConnection` now acquires `WithRefreshLock` and re-reads/re-evaluates the stored connection row before calling `Refresh`, preventing concurrent chat refreshes from racing on single-use refresh tokens and parking healthy accounts.
