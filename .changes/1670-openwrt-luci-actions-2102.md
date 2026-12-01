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
- Full VM lifecycle on 21.02.7, **invoked the way CI invokes it** (no `--ui`):
  ALL CHECKS PASSED, including the new stop/start pair and the `luci.cbi`
  runtime probe. The same run against the previous harness reproduced CI's
  three failures exactly (`opkg install luci-app-9router-go`,
  `luci controller installed`, `the LuCI CBI runtime is present`), which is
  what proves the mirror fix is the cause and not a coincidence.
- Chromium against the running VM: badge `running` -> **Stop** `stopped` /
  `no process` -> **Start** `running` / new PID -> **Restart** `running` / new
  PID, with an empty console.
