### Fixed
- **The LuCI page's Stop / Start / Restart buttons work again, and the page
  renders on 21.02.** Two defects, both silent:
  - The buttons posted through LuCI's `XHR` object, whose shape is not the same
    in any two releases. 21.02 exposes neither `XHR.request` nor `addCallback`,
    and it sets no `Content-Type` for a string body, so the POST arrived as
    `text/plain`, `luci.http.formvalue("action")` read nil and the endpoint
    answered `400 bad action` while the click looked dead. The request is now an
    explicit urlencoded `fetch`, which no LuCI release owns; the `XHR` branch
    survives only for a pre-2017 WebView.
  - The controller read the service state immediately after handing the command
    to procd, so Stop answered `running:true` and Start answered `running:false`
    - the previous state, reported as the new one. It now waits up to five
    seconds for the state the action asked for, and `stop_service` removes the
    pid file so a stopped gateway stops claiming to be alive.
- **`luci-app-9router-go` depends on `luci-compat`.** 21.02 moved the Lua CBI
  tree out of LuCI core; without the shim the page installs and then answers
  `500 module 'luci.cbi' not found`. The VM test asserts the runtime loads
  (`lua -e 'pcall(require, "luci.cbi")'`) instead of only that the controller
  file is on disk, which is what let the broken page pass.
### Changed
- **The VM suite targets OpenWrt 21.02.7 instead of 18.06.9**, in the workflow,
  the docs and the harness, and 18.06 is no longer a claimed release. The
  harness mirrors more than one dependency feed, one signed directory per feed,
  because `luci-compat` lives in the `luci` feed while `ca-bundle` lives in
  `base`; merging the indexes would mean serving a file whose signature cannot
  validate.
- **The stop/start cycle is a standing check.** `stop stops the gateway` and
  `start after stop brings the gateway back` run on every boot, because the
  buttons are what an operator reaches for when the gateway misbehaves.
### Verified
- `go test ./tools/ipkbuild/` and `scripts/openwrt-shell-harness.py` (45/45).
- Full VM lifecycle on **both** releases, invoked the way CI invokes it (no
  `--ui`): ALL CHECKS PASSED on 21.02.7 and on 23.05.5. The same run against
  the previous harness reproduced CI's three failures exactly (`opkg install
  luci-app-9router-go`, `luci controller installed`, `the LuCI CBI runtime is
  present`), which is what proves the mirror fix is the cause and not a
  coincidence.
- The LuCI page is now fetched through uhttpd with a real login on **every**
  run, not only under `--ui`. That single request proves the CGI entry, the
  dispatcher, the CBI runtime, the controller and the view together. The old
  `lua -e 'require("luci.cbi")'` probe could not: from 23.05 the Lua tree reads
  `_G.L`, a table the dispatcher builds while handling a request, so the probe
  failed with `template.lua:21: attempt to index field 'L' (a nil value)` while
  the page itself rendered - a red check that described the probe, not the
  install.
- Checks that read a bare command's last line now use a marker plus a retry.
  An empty serial transcript was being read as a value (`after=''` for a cron
  line that was present, `rc` for a helper that had answered), which reported
  working behaviour as broken. Two checks indexed the last line directly
  (`out.strip().splitlines()[-1]`), which raised `IndexError` on an empty
  transcript and took the whole harness down *after* every check had passed -
  the run then reported FAIL without naming a failing check, because the crash
  was in the reporting.
- Chromium against the running VM: badge `running` -> **Stop** `stopped` /
  `no process` -> **Start** `running` / new PID -> **Restart** `running` / new
  PID, with an empty console.
