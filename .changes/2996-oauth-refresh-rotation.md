### fix(providers): legacy OAuth refresh keeps a rotated refresh_token and omits empty client_secret

- `providers.RefreshTokenWithContext` now sends `client_secret` only when one is configured, matching the internal/proxy/oauth standard refresher — public-client providers (kimi-coding, qoder, codebuddy, cline) no longer receive an empty `client_secret=` parameter (#2931).
- A token-rotation response's `refresh_token` now surfaces through `OAuthTokenResponse` and `BuildConnectionUpdate`, so the rotated grant is persisted instead of overwritten with nothing — the next proactive refresh no longer fails `invalid_grant` on providers that rotate.
- A response without `refresh_token` still omits the key, keeping the refresh token already stored on the connection.
