### Added

- **An Android companion app for the gateway** (`feat(android)`). The gateway
  ran on a phone only under a shell: `9router-go` started from a terminal, the
  dashboard opened in a browser, and the binary could only be replaced by
  installing a new APK. The app makes the gateway a thing the device owns —
  a foreground service with a notification, a native shell around the dashboard,
  and the settings that cannot be reached from a page the gateway itself serves.

  - `AppHostActivity` hosts four native fragments (Home, Settings, Logs, About)
    behind one app bar and one drawer, so the drawer's header and the status
    refresh daemon exist once rather than per screen. A tab switch replaces the
    fragment, which is why the dashboard WebView reloads when the operator
    returns to it.
  - **Home** carries the gateway's status, its addresses, the reachability
    section and the tunnels, so the things an operator acts on are on the screen
    the launcher opens. The quick tunnel is offered once per visit and never on
    a resume: an operator who stopped it and came back to Home does not find it
    published again to a public `*.trycloudflare.com` URL.
  - **Settings** carries what the gateway reads on start — bind host and port,
    data directories, the dashboard password, the update channel — plus the
    token savers, which are 28 rows of prompt compression and were the reason
    Settings stopped being a screen that could be acted on.
  - **Logs** holds two tabs: the gateway's own output and the app's. `AppLog`
    mirrors every `android.util.Log` line to `app.log` beside `gateway.log`,
    under a mutex and capped at 512 KiB, because logcat needs a USB cable and an
    operator holding a broken gateway has neither.
  - **A newer gateway arrives as a newer APK.** The APK ships the binary as
    `lib9router.so` in the read-only native library directory, and Android
    refuses `exec()` of anything under the app's home directory since API 29,
    so there is no writable copy the app could stage and start instead. Both
    the app-side and the gateway-side update paths therefore decline to replace
    the binary in place: a gateway update is an APK update, through
    `InAppUpdater`, which verifies SHA-256 before installing.
  - **A dashboard auto-login toggle**, which stores the password the operator
    sets so the WebView opens already signed in rather than on the dashboard's
    own login form.

- **`cross-android-arm64`** builds the gateway for the APK to bundle. It is not
  a platform Go treats like the others: no `os/user`, no `/etc` lookups, and no
  NDK because the only published ABI is arm64. The name has to stay
  `9router-go-android-arm64`; the app matches the release asset by that string.

### Changed

- **The side navigation's header no longer reports the gateway's status.** The
  value already lives on Home, in the launcher's own status card above the same
  address list, and the drawer opens from Home in one tap. A second copy on
  every screen could only ever disagree with the card.

### Notes

- An Android gateway cannot reach the network without DNS: there is no
  `/etc/resolv.conf`, so the pure Go resolver falls back to `[::1]:53` and every
  outbound call fails with "connection refused", which reads as a provider
  outage. The app therefore passes `DNS_SERVERS` from the active network's link
  properties when it spawns the binary.
