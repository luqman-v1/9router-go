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
    finds nothing for a UCI name.
  - `host` is a selector of the addresses the interfaces actually carry, read at
    render time from LuCI's network model and from the kernel, plus "all
    addresses", "loopback only" and whatever value is currently stored. An
    explicit address still wins over the interface name, which is what keeps a
    loopback-only install loopback-only.
  - `all` is the selector's spelling of the empty option, so an existing config
    keeps its meaning and the gateway still binds every address by default.
### Fixed
- **The controller no longer needs `nixio`.** `require "nixio.fs"` returns nil on
  a minimal image, and a module-level local that the loader cannot resolve took
  the whole LuCI menu down with `attempt to index upvalue 'fs'` - on every page,
  not just this app's. The two probes are plain `io.open` at the point of use.
- **The VM suite installs the LuCI app in every run.** Its dependency roots were
  only widened under `--ui`, so a plain lifecycle run found the app's
  `luci-compat` dependency unresolvable; the app is installed either way.
- **Checks that raced the serial transcript now retry on a marker.** `uci show`,
  `opkg install` and the backup helper asserted on text that can arrive after
  the prompt; they assert on an echoed status (`cfg=`, `luci_rc=`, `backup_rc=`)
  or on a value the shell computes (`bound_match=`).
### Verified
- Full VM lifecycle on OpenWrt 21.02.7: **ALL CHECKS PASSED**, including three
  new standing checks - the listener follows the interface's address, an
  explicit address wins over it, and "all" binds every address.
- Rendered page on the running VM: the interface selector offers
  `all / lan / loopback` and the address selector offers
  `all / 127.0.0.1 / 192.168.1.15 (lan)`.
