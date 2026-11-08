### the Android app hosts its screens in one activity
The companion app was five activities, each with its own app bar, its own
drawer and its own copy of the status refresh daemon. Opening the dashboard
from Home meant leaving Home, and the drawer's header reported the gateway's
status on every screen — a value that could only ever disagree with the card
that is the operator's actual source of truth.

`AppHostActivity` now hosts four native fragments (Home, Settings, Logs,
About) behind a two-tab bottom navigation, with the dashboard as the second
tab in a WebView. `LauncherActivity`, `SettingsActivity`, `LogActivity`,
`AboutActivity`, `MainActivity` and `NavDrawer` are gone, along with their
`activity_*.xml` layouts: the app bar and the navigation are the host's, so a
screen that redrew them was drawing them twice.

Two things moved with the conversion rather than being rewritten:

- **`viewLifecycleOwner.lifecycleScope`** for the coroutines a fragment owns.
  A fragment's own `lifecycleScope` outlives its view, so a rotation during a
  settings save would resume into a destroyed view. `ReachabilitySection` and
  `DashboardSettingsSection` take the view they render into as a constructor
  argument, so a host can host them twice.
- **The status refresh** now lives on Home only, as the launcher's status card.
  The `probeAlive` daemon thread and `refreshStatus` were removed with the
  drawer header; `refreshVersion()` keeps the build line repainted.

The settings disclosure is now a server setting, so the Android app reads and
writes `advancedSettingsVisible` on `api/settings` instead of mirroring a
browser `localStorage` value into `SharedPreferences` and pushing it into the
WebView. `DashboardDisplayPrefs` carries a legacy local value over once when
the server has never stored one, then drops the key so a stale copy cannot win
on a later load. `DisclosureSettingStore` is the two-operation interface that
read path depends on, which is what makes the precedence decision testable
without a gateway.

`HomeLayoutTest` and `SettingsLayoutTest` were rewritten against the fragment
layouts; `NavDrawerTest` and `EnvReferenceTest` were deleted with the code they
covered. The acceptance criteria were checked on the source, not on the intent:
no `NavDrawer`, no `*Activity` and no `activity_*.xml` reference survives in
`app/src` outside a comment naming what replaced it.

Verified: `:app:compileDebugKotlin` and `:app:testDebugUnitTest --rerun-tasks`
(150 tests, 0 failures), `go test ./internal/db/`, `go test ./web/...`,
`bun test` (848 pass, 1 pre-existing failure in `autoPingSchedule.test.ts` —
the auto-ping scheduler's `claudeAutoPing.schedules`, unrelated to this
change), `bun run ratchet:svelte` (0 unresolved identifiers, 75 errors at
baseline), `bunx oxlint --deny-warnings`, and `bun run build` with the
`.br`/`.gz` variants present and smaller than their originals.
