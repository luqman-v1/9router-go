### Fixed

- **Remaining OAuth import and special connection vault sealing**: `saveFreePiConnection`, `HandleOAuthGrokCliBulkImport`, `saveKiroAPIKeyConnection`, `saveSpecialConnection`, `HandleOAuthImport`, `HandleOAuthKiroSocialExchange`, and `HandleOAuthCodexBulkImport` now persist connections through `Repo` vault APIs so credentials are sealed at rest when `ROUTER_MASTER_KEY` is configured.
