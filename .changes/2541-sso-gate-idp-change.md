### fix(sso): the SSO-only gate also fires when IdP fields change

- The OIDC and SAML test endpoints record a SHA-256 fingerprint of the exact configuration they proved into `ssoLastTestOk`; a failed client-secret check records nothing.
- `PUT/PATCH /api/settings` now gates a save whose merged configuration is SSO-only — on the `authMode` switch itself and on any IdP-field change of an already SSO-only instance — on a recorded pass over the same values, and refuses incomplete configurations with the missing field names.
- `ssoLastTestOk` is server-managed: protected from client writes and stripped from settings responses, so a pass cannot be forged through the API.
- Port of 9Router Pro v0.5.109-pro.16 (opt44/opt46) operator behavior; no UI ported.