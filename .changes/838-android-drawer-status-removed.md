### Changed
- **The side navigation's header no longer reports the gateway's status.** The
  header carried a status dot, a "Gateway stopped"/"Gateway running" label and
  a `host:port` endpoint line, painted by `NavDrawer.refreshStatus` on every
  screen's `onResume`.
  - Reason: the value already lives on Home, in the launcher's own status card
    above the same address list, and the drawer opens from Home in one tap. A
    second copy of it on every screen could only ever disagree with the card
    that is the operator's actual source of truth — which is the bug #923
    fixed for the running case, and the same disagreement in the other
    direction was still possible for a gateway stopped from the notification
    while Settings was open.
  - The header now carries only what the app bar cannot: the app name and the
    two version numbers (`App x · Gateway y`). The gateway's `-exp` channel
    marker still shows, so a bug report can still be matched to a binary.
  - `NavDrawer.refreshStatus` and the `probeAlive` daemon thread are gone
    with it, along with `status_dot`, `status_text`, `status_endpoint` in
    `nav_header.xml` and the `nav_endpoint` string. `refreshVersion()` keeps
    the build line repainted, and is the header's only per-attach work. The
    `status_dot_running`/`status_dot_stopped` drawables stay: Home, Settings
    and the tunnel cards still use them.
  - The four host activities (Launcher, Main, Log, About) no longer call
    `drawer.refreshStatus()` from `onResume`; `MainActivity`'s `onResume`
    became empty and was removed rather than left as an override that only
    called `super`.
  - Verified on an Infinix X6882 (Android 14): the drawer header shows
    `9router-go` plus `App 0.0.1-alpha · Gateway 1.9.16-exp.2` and nothing
    else on Home, Logs and About; the five menu rows are unchanged, the row
    for the open screen is still checked, and Home's own status card still
    shows `Stopped · 127.0.0.1:20130` with its dot.
