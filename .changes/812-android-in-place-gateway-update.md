### Android: update the gateway binary in place, without installing a new APK

The Android APK ships the gateway as `lib9router.so` in the app's native
library directory, which the system mounts read-only. Nothing running as the
app could replace it, so the only way to get a newer gateway onto a device was
to install a newer APK — which restarts the gateway, drops every in-flight
stream, and re-creates the WebView, all to change one binary.

- `internal/updater` gained `resolveSelfUpdateTarget`: on Android the update
  lands at `<DATA_DIR>/bin/lib9router.so` instead of over the running binary,
  staged from the bundled library on first use and kept on subsequent ones.
  `PerformSelfUpdate` and `RestartSelf` both read it, so an update applied by
  the gateway itself takes effect on the next start. The returned path is empty
  when there is no writable target, which is reported rather than attempted.
- `internal/tunnel` resolves the Android binary it actually has: `assetName`
  no longer fails with "unsupported platform" on `GOOS=android` (it names the
  linux-arm64 asset, which is the only one Cloudflare publishes), and
  `FindCloudflared` falls back to `NATIVE_LIB_DIR` — where the APK puts
  `libcloudflared.so` — after PATH and the data dir. A downloaded binary still
  wins over the bundled one, because it is the version someone chose.
- `make cross` builds `9router-go-android-arm64`, so the release feed carries a
  binary the in-app updater can match and verify. All six targets still build
  with `CGO_ENABLED=0`.
- The Android app gained the UI for it: Settings ▸ Network access binds the
  gateway to `0.0.0.0` so another device on the same Wi-Fi can reach the
  dashboard (the chosen address is shown, not a placeholder), and Settings ▸
  Updates ▸ "Update gateway binary only" checks the release feed, verifies the
  download against `SHA256SUMS.txt`, and stages it beside the running binary.
  `GatewayBinary.resolve` prefers the staged copy over the bundled one, so an
  applied update is the binary the next start runs.

Verified by building all six cross targets with cgo disabled, running the
`internal/updater` and `internal/tunnel` suites, compiling the APK, and
confirming the rebuilt `lib9router.so` inside the APK carries the new code.
