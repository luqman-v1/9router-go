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
### Verified
- Full VM lifecycle on OpenWrt 21.02.7: **ALL CHECKS PASSED**, including three
  new standing checks - the listener follows the interface's address, an
  explicit address wins over it, and "all" binds every address.
- Rendered page on the running VM: the interface selector offers
  `all / lan / loopback` and the address selector offers
  `all / 127.0.0.1 / 192.168.1.15 (lan)`.