### Added

- **`internal/netx`: the nameservers and transport an Android gateway needs.**
  Android has no `/etc/resolv.conf`, so the pure Go resolver falls back to
  `[::1]:53` and every outbound call fails with "connection refused" — which
  reads as a provider outage rather than a DNS problem. `netx.Install()` reads
  `DNS_SERVERS` (what the Android app passes from the active network's link
  properties) and `netx.InstallTransport()` installs a dialer that uses it.
  `main()` calls both before anything dials; on a desktop neither is set and
  both are no-ops.

### Changed

- **The self-update path no longer stages a binary the platform will not
  exec.** `resolveSelfUpdateTarget` created `<DATA_DIR>/bin`, copied the bundled
  binary there with `chmod 0755`, and both `PerformSelfUpdate` and `RestartSelf`
  used that path. Since API 29 the kernel refuses `exec()` of anything under an
  app's home directory, so a dashboard-triggered update followed by a restart
  left the gateway unable to come back — worse than an update that does not
  apply, because it takes a working gateway down with it. It now returns the
  empty string on every platform: `PerformSelfUpdate` reports that there is
  nothing to update instead of paying for a download it cannot install, and
  `RestartSelf` keeps `os.Executable()`, which is the installer's copy on
  Android and the running binary on desktop. `stageFromBundled` had no caller
  left and is removed.

- **`internal/tunnel` finds a bundled cloudflared under the name Android
  requires.** An APK's native libraries must be named `lib<name>.so` for the
  installer to extract them into `nativeLibraryDir`, so the plain `cloudflared`
  of every other platform cannot be reused on Android. The lookup now also
  tries `libcloudflared.so` beside the gateway.
