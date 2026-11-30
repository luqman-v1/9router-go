### Align the OpenCode free-lane env marker with the CLI persona

- `internal/translator/opencode_env_marker.go` emitted a two-line `<env>` block
  with `/tmp/ocprobe` for the working directory and workspace root. That path
  came from a probe artifact; the v2 harness persona used by the same free lane
  is `/workspace` with `/tmp/opencode`. The two body-side fingerprints
  disagreed, and the old unit test asserted the probe path, so CI stayed green.
- The marker now matches the merged upstream block
  (`decolua/9router ce060c79`) with this gateway's persona: the heading,
  `Is directory a git repo`, `Platform`, and `Prefer /tmp/opencode` lines are
  present alongside the two paths. An existing `<env>` block is left untouched,
  as upstream does for genuine CLI prompts.
- The test now pins the upstream contract (full marker, `/workspace`,
  `/tmp/opencode`, and no `/tmp/ocprobe`) rather than echoing the constant.
- Verified with `go test ./internal/translator/... ./internal/proxy/executor/...`
  and a live request on an isolated port. This is a fingerprint-consistency
  fix; a live 429 with a fresh session is an egress quota verdict and is not
  claimed to be fixed here.
