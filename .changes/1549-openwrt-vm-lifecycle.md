### OpenWrt: the package now installs, and the VM suite walks its whole lifecycle

`opkg` refused the package with `Malformed package file`, and the VM suite could
not boot an image, so every assertion after the install was dead code. Both are
fixed and the suite is green on a real 23.05.5 image (29 checks).

**The `.ipk` was in the wrong container.** `tools/ipkbuild` wrote an `ar`
archive (`!<arch>`), which is Debian's layout. OpenWrt's opkg — 2022-02-24 in
23.05.5 and the 18.06.9 build alike — reads a **gzip-compressed tar** holding
`debian-binary`, `control.tar.gz` and `data.tar.gz`, and answers anything else
with `Malformed package file` before it looks at the contents. That is what made
the bytes look fine on the host (they parsed as `ar`) while the guest rejected
them. The builder now writes the tarball layout official packages use, and
`TestIpkArchiveLayout` pins the container itself (`1f 8b`, plus the member
names), so a regression cannot pass on a package that merely parses.

**The suite could not boot a stock image.** These images run the serial console
with busybox `askfirst`: they print `Please press Enter to activate this
console.` and drop straight to a root shell, never a `login:` prompt. The suite
waited for `login:`, so it hung on every runner. It now presses Enter, accepts
either a login prompt or the shell, and moves the guest LAN onto the slirp
subnet (`10.0.2.15/24`, gateway `10.0.2.2`, DNS `10.0.2.3`); the stock
`192.168.1.1/24` left the package server unroutable and fw4 rejected the foreign
source with `Operation not permitted`.

**The install ran out of disk, which looked like a failed install.** The combined
image is 98 MB with ~80 MB free, while the binary is 50 MB and `postinst` keeps
a second runtime copy under the data dir. `cp` failed with `No space left on
device`, `postinst` fell back to the read-only package binary, and the gateway
still reported success — so `init.d status`, `/health` and every later assertion
failed for a reason that had nothing to do with them. The suite mounts the data
dir on a 256 MB tmpfs, which is the only tree that needs the room; the install
tree still goes to flash.

**Assertions that had never run were wrong.** `procd` prints `running`, not
`is running`; `9router-go-feed status` answers `not registered` with rc=1 until
a feed is registered (the suite asserted rc=0 before registering one); `logger
-t 9router-go` writes `9router-go: installed`, not `9router-go installed`; and
the 21 MB fetch needs more than the 90-second default command budget.

**The serial harness lost output.** A prompt left in the buffer satisfied the
expected pattern before a command had printed a byte, so a command that plainly
succeeded in the serial log was reported as a failure with no output, and the
loses compounded into the next commands. Every command now ends with a token
whose console echo (`echo "MR""K1"`) cannot be confused with its output
(`MRK1`), and the log slice accounts for reader-side trimming.

**Known limit, asserted rather than hidden.** The feed is unsigned. opkg 2022 —
22.03 and later, 23.05.5 included — verifies `Packages.sig` and discards a list
that has none: measured on 23.05.5 the feed serves `Packages.gz` with 200 and
`Packages.sig` with 404, opkg logs `Signature file download failed. Remove wrong
Signature file.`, and `opkg install <name>` afterwards answers `Unknown package`.
Setting `option check_signature 0` does not change any of that on that image,
measured the same way. The suite therefore asserts the rejection it actually
gets and then reinstalls from the fetched file, which runs the same `postinst` —
so the upgrade in place, the cron entry, the JWT secret and `open_lan` are still
covered. A signed feed would let this become a real `opkg upgrade` assertion.

**What the 23.05.5 run covers now:** boot to a shell, LAN on slirp, package
fetch and install, service status, `/health`, the generated `uci` config, backup,
the feed helper, the LuCI package and its Lua controller, the postinst log line,
feed registration and `opkg update`, a reinstall through `postinst`, cron
idempotency, JWT-secret preservation, the service after a reinstall, `open_lan`
on and off across restarts, and removal (no listener, no cron line, no firewall
rule, database intact).
