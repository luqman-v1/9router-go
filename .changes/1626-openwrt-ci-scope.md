### OpenWrt CI skips itself on changes that cannot affect it
`openwrt-vm-test.yml` ran on every pull request — roughly 25 runner minutes booting two OpenWrt images — for changes that never touched the package. The job now starts, diffs the branch against its base, and skips every remaining step unless the diff matches `openwrt/`, `docs/OPENWRT.md`, `scripts/openwrt-*`, `tools/ipkbuild/`, `VERSION`, `Makefile`, or the workflow file itself.

`on: paths:` is deliberately not used: this job's name is a required status check, and a workflow filtered out before it starts never reports, which leaves every unrelated PR stuck on "Expected" and unmergeable. The job still starts, decides in seconds, and reports success when it skips — so the check stays green and the branch-protection rule keeps working unchanged.

`workflow_dispatch` always runs, and an uncomputable diff (force-push, unknown base commit, unreadable `git diff`) fails open to running, because silently skipping a real OpenWrt regression costs more than one wasted run.

Trade-off, stated rather than hidden: a pure Go change no longer boots a real image, so a package that builds but does not install would now be caught by the release job instead. The Go unit and integration suites still gate the binary itself. Adding `cmd/` or `internal/` to the pattern list turns the VM back on for nearly every PR, which is what this change exists to stop.

Verified with `actionlint` v1.7.12 (exit 0, no findings), a YAML parse of the job (12 steps, 10 gated on the scope output), and the match list exercised against 13 paths: the seven that must trigger (`openwrt/9router-go.init`, `docs/OPENWRT.md`, `scripts/openwrt-vm-test.py`, `tools/ipkbuild/main.go`, `VERSION`, `Makefile`, the workflow itself) and six that must not (`internal/handlers/chat/chat.go`, `web/src/App.svelte`, `docs/QUICKSTART.md`, `docs/OPENWRT.md.bak`, `scripts/other.py`, `CHANGELOG.md`).
