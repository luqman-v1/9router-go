### Fixed
- **The `.ipk` files install on a real OpenWrt again.** `tools/ipkbuild` wrote
  the package as an `ar` archive, the Debian container format. opkg's reader is
  libarchive-based and parses a gzipped tar, so it took the ar member listing
  for package metadata and every install ended in `Malformed package file` /
  `Failed to extract control file` - on 18.06 and 23.05 both, so the package
  installed on no device at all. The package is now what opkg expects, a
  gzipped tar holding `debian-binary`, `control.tar.gz` and `data.tar.gz`, with
  the member order and digests unchanged, so the feed index and layout are
  untouched. The LuCI package carries the same fix.
- **The VM suite's install assertion is what stopped this reaching a device.**
  The suite reported `PASS` for the boot without ever reaching a shell, and its
  install check matched the echoed command line, so a package that never
  installed read as green. Both are fixed on this branch, and with them the
  container defect above became visible: `opkg install` failed on every image
  for a reason no test had ever looked at.

### Verified
- `go test ./tools/ipkbuild/` - member order, digests, index/file agreement,
  arch aliasing and the LuCI tree.
- `python3 scripts/openwrt-vm-test.py --image openwrt-18.06.9-x86-64-combined-ext4.img`
  `--ipk-dir dist/ipk/x86_64 --dep-feed .../18.06.9/packages/x86_64/base`:
  `opkg install 9router-go` completes and `Configuring 9router-go` appears in
  the transcript, where the same run with the `ar` package failed with
  `Malformed package file`. The rest of the lifecycle (start, `/health`, feed
  register/upgrade, `open_lan` rule, removal) follows the package installed this
  way.
