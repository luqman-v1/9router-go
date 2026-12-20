### fix(dashboard): first-run setup wizard autofocuses

- `focusPasswordField` queried `#login-password`, which exists only in the
  normal-login branch, so a fresh loopback install (wizard branch renders the
  `setup-password` input) mounted with nothing focused. It now queries the
  `[data-login-focus]` attribute — stamped on each branch's primary input
  (setup wizard, must-change, login), and the branches are mutually exclusive,
  so exactly one element matches everywhere.
- Pinned by `web/src/components/LoginView.test.ts` (RED on the pre-fix tree:
  helper still queried the id; GREEN: attribute + stamp assertions pass).
