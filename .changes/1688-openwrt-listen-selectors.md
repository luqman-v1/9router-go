### Added
- **The LuCI page picks the listen interface and address from a list.** The
  free-text `host` field asked an operator to know the router's addresses by
  heart and to retype one after every DHCP change.
  - `interface` is a selector of the interfaces in `/etc/config/network`, plus
    "all". The value is a **name**, not an address: the init script resolves it
    when the service starts, so a lease that changes needs no edit. `lan` is a
    bridge called `br-lan` and `wan` may be a PPP link, so the name is resolved
    through `ubus network.interface.<name> status` (falling back to `ifstatus`,
    then the configured device) rather than `ip addr show dev <name>`, which
    finds nothing for a UCI name and would have silently widened the listener to
    every address.
  - `host` is a selector of the addresses the interfaces actually carry, read at
    render time from LuCI's network model and from the kernel, plus "all
    addresses", "loopback only" and whatever value is currently stored. An
    explicit address still wins over the interface name, which is what keeps a
    loopback-only install loopback-only.
  - `all` is the selector's spelling of the empty option, so an existing config
    keeps its meaning and the gateway still binds every address by default.
### Fixed
- **`TestHandleMeStatusPayload` no longer depends on the day it runs.** The
  `/v1/me/status` windows are computed from the wall clock, so the fixture
  placed its second usage row at `weekStart - 24h`. That row is inside the month
  on every day except the 1st through the 7th, where the ISO week start lands in
  the previous month — so `usage.thisMonth` came back one row short for roughly
  the first week of every month, and `test`, `Coverage` and `Race detector`
  went red on those dates with nothing wrong in the handler. The handler reads
  the clock through a `meStatusClock` variable (the same pattern
  `internal/db/rotation.go` uses), the test pins it to a fixed day, and each
  row now occupies a distinct window — day, month-only and pre-month — so day,
  week, month and lifetime each assert their own count.
- **The VM harness pins the listen-interface resolution** that the review
  found missing: it reads the address from the guest, restarts with
  `interface=lan`, and asserts the listener landed on that address, plus
  explicit-address-wins and the default of binding every address. The buggy
  build emits `bound_match=no`; the fixed one emits `bound_match=yes`.
### Verified
- Full VM lifecycle on OpenWrt 21.02.7: **ALL CHECKS PASSED**, including the
  three listen-selector checks above.
- `go test ./internal/handlers/chat/ -run TestHandleMeStatus` passes on the
  date that previously failed (2026-12-01) and on a pinned day whose rows sit in
  three distinct windows.