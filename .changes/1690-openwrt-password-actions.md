### Added

- **OpenWrt: change or reset the dashboard password from LuCI.** The 9router-go
  page now carries a credential block: current/new/repeat fields with a *Change
  password* button, and a *Reset to initial password* button for an operator who
  is locked out of the dashboard. Both reach the gateway's own API from the
  router, which is the only place the reset route accepts a caller from.

  - `PATCH /api/settings` needs a dashboard session, which a LuCI operator does
    not have. The controller presents the gateway's CLI token instead — the same
    value `internal/auth/clitoken.go` derives — obtained from a new
    `9router-go token` subcommand so the derivation has one implementation
    rather than a Lua copy that can drift.
  - `POST /api/auth/reset-password` is loopback-only and demands
    `{"confirm":true}`; the controller makes exactly that call, so recovery no
    longer needs SSH.
  - `curl` is a new package dependency: busybox `wget` can neither send a PATCH
    nor report a status code, and the status is what separates "wrong password"
    (401) from "the gateway is not answering".
  - The VM harness now mirrors the `packages` feed and follows virtual
    dependencies through `Provides:`, so `curl`'s `libcurl` resolves to
    `libcurl4` instead of stopping the walk.

### Verified

- OpenWrt 21.02.7 VM, full suite: 29 checks pass, LuCI page renders with the
  credential block, and all four paths answer correctly over HTTP — short
  password, mismatched confirmation, wrong current password, successful change,
  and reset.
- Browser click-through on the same VM: each message renders in the page, and a
  successful change is confirmed by logging in to the dashboard with the new
  password (`200 {"success":true}`).
