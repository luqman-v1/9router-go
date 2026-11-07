### Android: Token Saver becomes its own screen in the drawer
The token savers were the first category of the Settings screen. They are now a
destination in the side navigation, and Settings no longer renders them.

The reason is the count. RTK, Caveman, Ponytail, Headroom and the semantic
cache are 28 rows of prompt compression sitting under the gateway's own six -
addresses, data folders, password, network, updates, appearance. A screen that
long stops being something to act on and becomes something to scroll, and the
rows the operator changes most often while working were the ones buried
furthest down.

- `NavDrawer` gained `Destination.TokenSaver`, wired the same way as the other
  six - one entry in `titleRes`, `goTo`, `menuId` and `destinationFor`, so the
  drawer row, the app-bar title and the checked item cannot disagree. The row
  sits between Tunnels and Settings, where the rows it was moved out of are.
- `DashboardSettingsSection` keeps one definition of those rows in
  `buildTokenSavers()`, now called from `build()` only when the section is
  opened with `tokenSaverOnly`. Both screens run the same code, so a field
  added there appears on both and neither can drift from what the dashboard
  calls it. `buildSaveBar()` is extracted the same way, because the save and
  reload buttons are also shared.
- `TokenSaverActivity` is that section in its own activity: the same store, the
  same delta-only save, the same reload on `onResume`. The dashboard is still
  the source of truth and there is no local copy to reconcile, which is why an
  edit made on a desktop dashboard shows up here after a resume.

Verified on an Infinix X6882 (Android 14): the drawer row is present and
checked when the screen is open, the screen renders all 28 rows with the values
the dashboard holds, Settings now starts at "Security and access" with no token
saver rows below it, and a value typed on the new screen reaches the
dashboard's settings row.
