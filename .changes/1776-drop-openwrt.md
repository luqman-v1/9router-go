### chore(openwrt): drop the OpenWrt package, LuCI app and opkg feed

The OpenWrt packaging is out of scope for this repository, so it is gone
rather than left to rot. Removed whole: the `openwrt/` package recipes and
`luci-app-9router-go/`, the `tools/ipkbuild` `.ipk` writer with its test
suite, the `openwrt-vm-test.yml` QEMU job and its `scripts/openwrt-*`
harness, the `opkg-feed.yml` Pages feed, `docs/OPENWRT.md`, the OpenWrt
install sections of `README.md` and `wiki/installation.md`, the four LuCI
screenshots, and the `Makefile`'s `ipk`/`ipk-bins` targets with their `IPK_*`
variables.

`release.yml` no longer builds or publishes `ipk-assets/*`, and
`.gitattributes` no longer pins `openwrt/**` to LF.

Nothing in the Go gateway, the dashboard or the `/v1` contract referenced any
of it. `tools/ipkbuild` imported the standard library only, so `go.mod` and
`go.sum` are untouched; `CHANGELOG.md` keeps its release history.

Verified: `go build ./...` and `go vet ./...` clean, `make help` exits 0 with
no `ipk` target, `actionlint` v1.7.12 reports no findings on the edited
workflows, and `grep -ri openwrt` over the tree returns nothing outside
`CHANGELOG.md`.
