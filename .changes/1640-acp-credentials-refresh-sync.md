### Fixed

- **agy-acp OAuth credential refresh sync**: `resolveACPCredentials` and `ownACPCredentials` now re-read the refreshed connection row after `forceRefreshOAuthToken` and refresh expired own-row connections so rotated single-use `refreshToken` values and updated `expiresAt` timestamps reach `agy-acp`.
