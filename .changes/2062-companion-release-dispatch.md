### ci(release): dispatch the OpenWrt and wiki companions too

The release workflow asked one companion (`9router-go/android`) to build for the
tag it had just published. The other two companions had the same gap in reverse:
`9router-go/openwrt` only built packages for a tag somebody cut by hand, and
`9router-go/wiki` only refreshed its mirror on a daily cron, so a release could
ship with packages and published docs still describing the previous one.

The dispatch step now posts `gateway-release` (same event, same
`{tag, channel}` payload) to `9router-go/android`, `9router-go/openwrt` and
`9router-go/wiki`, in that order and in one loop. The receiver side is each
repository's own change: openwrt replays `scripts/release.sh --yes <tag>` and
then dispatches its `release.yml` for the tag; the wiki adds
`repository_dispatch` to `sync-upstream.yml` and mirrors the released tag rather
than `main`.

Nothing else moved: the step still runs only for a tag push, still classifies the
channel from the tag, still skips when `APP_DISPATCH_TOKEN` is unset, and still
prints every accepted repository because a repository with no matching
subscriber answers 204 and starts nothing.
