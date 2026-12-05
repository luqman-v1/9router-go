### refactor(oauth): split the device flow by start, poll and Qoder identity

`internal/handlers/oauth/device.go` was 1019 LOC holding four separable
domains: the shared HTTP helpers and both HTTP handlers, the per-provider
`*Start` calls, the simple `*Poll` calls, and the Qoder poll family (OAuth
nonce exchange plus team-identity resolution).

| File | LOC | Domain |
|---|---:|---|
| `device.go` | 313 | `deviceProviders`/`deviceSupported`/`deviceCanonical`, `awsRegionPattern`, `deviceClient`, the two log/format helpers, `HandleDeviceStart`, `deviceStart`, `HandleDevicePoll`, `devicePoll`, `deviceTokens`, `savedConn`, `saveDeviceConnection` |
| `device_start.go` | 307 | `postJSON`/`postForm`/`getJSON`, then `qoderStart` … `codebuddyStart` with their header/URL helpers |
| `device_poll.go` | 265 | `kilocodePoll`, `grokcliPoll`, `githubPoll`, `kiroPoll` + `kiroProfileArn`, `kimiPoll`, `codebuddyPoll` |
| `device_poll_qoder.go` | 187 | `qoderOpenAPIBase`, the token-lifetime const, `qoderIDVal`, `qoderOrgIdentity`, `qoderFirstNonEmpty`, `applyQoderTeamIdentity`, `qoderPoll` |

No behavior, URL, form field, or signature change. Declaration set 43→43.

### Lint on the moved code

The `--new-from-rev` ratchet treats moved code as new, surfacing findings the
baseline hid. Two classes, both fixed the way sibling files in this package
already do it:

- `errcheck` ×7 — `defer resp.Body.Close()` → `defer func() { _ = resp.Body.Close() }()`.
- `errorlint` ×7 — `%v` → `%w` for the wrapped cause. Where the old code
  combined `err != nil || status != http.StatusOK` in one branch, the two
  conditions are now separate: `%w` with a nil `err` would print
  `%!w(<nil>)`. This mirrors `nous.go`, `minimax_code.go` and
  `muse_device.go`, which already split the same way. The status-only branch
  keeps its message text with `status %d` instead of `%v status=%d`.

No caller or test inspects these error strings (`rg` over the tree); the
`poll_failed:` / `authorization_pending` sentinels that callers do compare
against are unchanged.

Refs #1516
