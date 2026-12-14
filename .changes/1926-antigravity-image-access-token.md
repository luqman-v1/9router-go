### Fixed

- Antigravity image generation/edits (`/v1/images/generations`, `/v1/images/edits`) no longer fail with an upstream 401 on OAuth connections: `tryAntigravityImageConn` resolved the bearer via `chat.ExtractAPIKey`, which prefers the stale login-time `connData.APIKey` copy that a token refresh does not rotate. It now prefers `connData.AccessToken` (mirroring the chat lane's `resolveProviderAuthToken`), falling back to `ExtractAPIKey` only when the access token is empty so API-key-only connections keep working.
