### Android: edit the dashboard's settings from the native Settings screen
The dashboard's settings were only reachable in a browser. An operator holding
the phone had to open the dashboard in a WebView to change a token saver or an
auth mode, while the gateway's own settings sat two taps away natively. The
native screen now edits the same settings row, so both surfaces act on one
value and the last write wins.

- `DashboardSettings` carries every writable field the dashboard exposes —
  token savers, security and SSO, routing, retention, system prompt, tunnel and
  proxy, branding, updates — as one typed model with the wire names spelled out
  in `writableKeys`. A field the `GET /api/settings` body omits stays `null`
  rather than defaulting to `false` or `0`, because an unset field is not the
  same as a disabled one and a `0` written back would set a limit of zero.
- `DashboardSettingsStore` reads and writes through the same
  `ApiClient`/`CliToken` path the dashboard's own requests use, so there is no
  second auth path. A save sends only the delta, read back from the editors
  rather than from a local copy: the dashboard is the source of truth, and a
  write built from a stale read would resurrect a value the dashboard had
  already changed. Nothing is cached, so there is no second copy to fall out of
  date and no last-writer conflict to resolve. The screen re-reads on every
  `onResume`, which is what makes an edit on a desktop dashboard visible here.
- The password is the one field that cannot round-trip: the server strips it
  from the GET response and answers with a derived `hasPassword`, so it is
  written through the existing `currentPassword`/`newPassword` call instead of
  the settings row. `password` and `mitmSudoEncrypted` are refused locally
  before the round trip, and the server's own 400 remains the authority.
- The screen is built in code rather than XML. The field list is the
  dashboard's own and changes upstream, so one layout resource per category
  would have to be re-declared whenever a key is added; `category`/`row` plus
  the `Editor` controls make a new field a few lines. `GatewayConfig
  .dashboardUrl()` now rewrites a wildcard bind (`0.0.0.0`, `::`) to loopback,
  because a wildcard is not a destination — the app talking to its own gateway
  was connecting to `0.0.0.0` and failing, which is also why the dashboard's
  health probe in `MainActivity` used to burn its whole 20 s budget. The
  address shown to other devices still comes from the stored host unchanged.

Verified on an Infinix X6882 (Android 14): the section renders below the
gateway's own settings with values read from the dashboard, an edit typed
natively reaches the dashboard's settings row, and a value changed on the
dashboard is picked up by the native screen after a resume.
