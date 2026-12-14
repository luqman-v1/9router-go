### ci(release): dispatch the new version to every repository in the org

The release workflow named its receivers by hand — `android`, `openwrt`, `wiki`
— so a repository added to the `9router-go` organisation stayed invisible to a
release until somebody edited that list. The fan-out now lives in one reusable
workflow that asks the org API for the repositories: archived and disabled ones
are skipped, everything else receives `gateway-release` with `{tag, channel}`
for the tag the release published.

Both channels are covered. A tag push dispatches that tag (stable or
experimental, classified from `*-*` as before). The workflow is also runnable by
hand for recovery: `channel=both` sends the newest stable tag *and* the newest
experimental tag to every repository in one run, and an explicit `tag` overrides
the channel entirely. That is the path after a broken receiver, or to seed a
repository that was added to the org later.

`release.yml` keeps only a job that calls it, `if: !cancelled()` so a failed
Telegram step cannot silence the dispatch, and non-fatal because every artifact
is published before it starts.
