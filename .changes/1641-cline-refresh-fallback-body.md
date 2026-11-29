### Fixed

- **Cline OAuth refresh fallback**: `RefreshCline` now keeps the original `403 Forbidden` response body readable if the direct fallback request fails, closes non-nil response bodies on transport errors, and falls back to explicit `expiresIn` when `expiresAt` is invalid or non-positive.
