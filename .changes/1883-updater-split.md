### refactor(updater): split version checking, the self-update download and the restart lane

`internal/updater/updater.go` was 875 LOC covering three independent lanes
that only share the package-level version/cache state:

| File | LOC | Domain |
|---|---:|---|
| `updater.go` | 320 | Version + cache: `CurrentVersion`, the two default URLs, `DefaultCheckInterval`, the mutex/state block, `UpdateInfo`, `UpdaterStatus`, the auto-update flag, `GetCachedInfo`/`GetStatus`, `CheckUpdate`, `cacheUpdateInfo`, `StartBackgroundCheck`, `runCheckCycle`, `CompareVersions`, `autoApplyAllowed` |
| `updater_check.go` | 215 | The two remote sources: `checkManifest` (version.json), `checkGitHubReleases` + `githubReleasesAPI`, `archAliases`, `matchReleaseAsset` |
| `updater_download.go` | 321 | `PerformSelfUpdate`, `selfExecutable`, `extractExecutableBytes`, `scoreArchiveEntry`, the four format sniffers, `ComputeSHA256` |
| `updater_restart.go` | 106 | `resolveSelfExecutable`, `RestartSupported`, `RestartSelf`, `restartSelf`, `restartArgs` |

No behavior, URL, header, or signature change. Declaration set 36→36.

### Lint on the moved code

| Finding | Fix |
|---|---|
| `errcheck` ×2 | `defer resp.Body.Close()` → `defer func() { _ = resp.Body.Close() }()` |
| `errcheck` | `defer os.Remove(tmpPath)` → `defer func() { _ = os.Remove(tmpPath) }()` |
| `errcheck` ×2 | `defer gzReader.Close()` / `defer rc.Close()` → checked-close form |
| `errcheck` | the error-path `tmpFile.Close()` → `_ = tmpFile.Close()` (the write already failed; not actionable) |
| `errorlint` | `err == io.EOF` → `errors.Is(err, io.EOF)` (the tar reader may wrap) |
| `noctx` | `exec.Command` in `RestartSelf` carries `//nolint:noctx` with the reason |

**One fix is not a lint cleanup but a real hardening**, and it is the only
change to a verification path:

```go
tmpFile.Close()   // was: result discarded
```
became
```go
// The close result is load-bearing: a short write at flush time would leave
// a truncated image that the rename below installs over the running binary.
if err := tmpFile.Close(); err != nil {
    return fmt.Errorf("flush binary to temp file: %w", err)
}
```

A buffered write that fails at flush is exactly the case the rename path would
otherwise publish as a successful update. The `//nolint:noctx` on
`exec.Command` is deliberate and matches `internal/daemon/daemon.go:141`,
which spawns a replacement process the same way: a context-bound command is
killed when its parent context is cancelled, which here is the process being
restarted.

Refs #1516
