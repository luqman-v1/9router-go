### fix(dashboard): Security tab opens on installs with login disabled

Closes #3061.

- The `/api/security/lockouts` read was the last always-protected dashboard fetch still routed through the global `request()` helper. On an install with dashboard login disabled it answers `401` (there is no admin session), and that 401 bounced the operator off the **Security** tab to **Endpoint & Key**.
- The read now degrades to an empty list — the same treatment the TOTP status read already gets (#2663) — so the Security tab loads and only the lockouts card renders empty.