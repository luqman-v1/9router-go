# 9router-go on Android (native)

The gateway runs natively on Android as a real arm64 process, not as a
server-side proxy with a mobile client. The dashboard is the same Svelte
bundle the desktop binary serves, so every feature lands on both without a
second implementation.

Verified on a Redmi 4 (`santoni`), Android 10 (API 29), **non-root**, 2026-11-02:

| Check | Result |
| --- | --- |
| `GOOS=android GOARCH=arm64 CGO_ENABLED=0 go build` | Success, 40 MB stripped |
| Binary executes on device | `9router-go version 1.9.15-exp.16 (android/arm64)` |
| Listens on `127.0.0.1:20130` | `HTTP/1.1 200 OK` |
| Listens on `0.0.0.0:20131` | Success (usable as a LAN gateway) |
| Port 80 | **Fails** — `bind: permission denied`; use a port above 1024 |
| Memory | VmRSS 24.7 MB |
| SELinux `Enforcing` | Not a blocker |
| `/data/local/tmp` | Writable by `adb shell` (uid `shell`), no `noexec` |
| `android/arm` (32-bit) | **Fails** — needs cgo. arm64 only. |

Runtime proof of the packaged APK on the same device, 2026-11-02:

| Step | Result |
| --- | --- |
| Install + launch | `com.ninerouter.go` running; child `lib9router.so` PID 21709, PPID = app, **RSS 24.2 MB** |
| `GET /health` | `HTTP/1.1 200 OK` `{"status":"ok"}` |
| `GET /api/version` | `{"os":"android","arch":"arm64","goVersion":"go1.27.3",...}` — egress to GitHub works, so DNS resolves from the app |
| Screen off, 25 s | gateway still alive, listener still answers (foreground service beats Doze) |
| `POST /api/version/shutdown` with derived CLI token | `HTTP/1.1 200 OK` `{"message":"Shutting down...","success":true}`, then `Connection refused` — graceful drain, listener released |
| Reopen app after stop | gateway back up as a new PID with `/health` answering |
| WebView dashboard | login page renders, and after entering the default password the full dashboard loads — sidebar, `v1.9.15-exp.16`, API Keys, Providers, Usage |

Three WebView bugs were visible only by looking at the screen, and none of them
would have been caught by an endpoint test:

1. **`ERR_CLEARTEXT_NOT_PERMITTED`** — `network_security_config.xml` existed but
   was never referenced from the manifest, so it did nothing. The attribute
   `android:networkSecurityConfig` is what makes it apply.
2. **`ERR_CONNECTION_REFUSED`** — the WebView navigated before the child process
   was listening. Measured on the device: the port is refused for about 3 s and
   answers from ~4 s. The activity now polls `/health` before navigating, with a
   20 s budget, instead of loading the URL immediately.
3. **A dead dashboard after an endpoint stop** — `MainActivity` skipped
   `GatewayService.start()` when a static `isRunning` flag was still true, so
   reopening the app showed an error page with no way back. The service is now
   always asked and checks its own child process.

The WebView content itself was a placeholder until `bun run build` produced the
real `web/dist`; the binary embeds it at compile time, so a dashboard fix means
rebuilding both the Go binary and the APK.

## Layout

```
android/
  settings.gradle, build.gradle        Gradle root
  gradlew, gradle/wrapper/             Gradle 8.7 wrapper
  local.properties                     sdk.dir (generated, gitignored)
  app/
    build.gradle                       minSdk 29, targetSdk 34, Kotlin
    src/main/AndroidManifest.xml       permissions, service, activities
    src/main/java/com/ninerouter/go/
      GatewayBinary.kt                 resolves the binary in nativeLibraryDir
      GatewayConfig.kt                 data dir, host, port, tunnel, autostart
      GatewayService.kt                foreground service, owns the child process
      GatewayStop.kt                   stop via endpoint + derived CLI token
      GatewayNotification.kt           persistent notification + stop action
      TunnelDaemon.kt                  runs cloudflared / tailscaled as children
      MainActivity.kt                  the dashboard WebView + settings entry
      SettingsActivity.kt              native config and run/restart/stop controls
      BrowserActivity.kt               address bar + WebView for checking the dashboard
    src/main/res/                      layout, strings, theme, vector icon
    src/main/jniLibs/arm64-v8a/        lib9router.so, libcloudflared.so (built, gitignored)
```

## Native screens

The dashboard is served *by* the gateway, so it cannot configure the gateway's
own bind address — changing the port from a page that is being served on that
port takes the page away with it. That is what the native screens are for.

**Settings** (`SettingsActivity`) holds the values the Go side reads as
environment variables: `DATA_DIR`, `HOST`, `PORT`, plus the tunnel selection and
an autostart switch. Each field carries its environment variable name as helper
text so a misconfiguration can be traced without reading source. Validation is
live — a port outside 1024..65535 is rejected before the press, because an app
cannot bind a privileged port and the resulting `bind: permission denied` reads
like a crash.

**Run / Restart / Stop** act on the service. Restart is the only way to apply a
changed host, port or data directory, and the settings screen says so. The
status is read from the child process rather than from the intent that was sent,
so a gateway that failed to start shows Stopped rather than Running.

**Browser** (`BrowserActivity`) is opened from Settings on purpose. Its job is to
check the dashboard from outside the app that serves it: the gateway can be up,
`/health` can answer 200, and the dashboard can still be blank, because the
embedded `web/dist` is compiled into the Go binary and a stale binary serves a
stale dashboard. The address bar is always visible, and the error view names the
exact URL and the exact error code rather than showing a blank rectangle.

## Tunnels

Both daemons are Go binaries shipped as native libraries and launched as child
processes, exactly like the gateway — `nativeLibraryDir` is the only writable
path an app may `exec()` from.

- **Cloudflare** (`libcloudflared.so`): a quick tunnel, which needs no account
  and no token. It prints a `*.trycloudflare.com` URL on start, which
  [TunnelDaemon] scrapes from the log with a bounded wait, because cloudflared
  has no structured way to report it. Built from source in
  `scripts/build-android.sh` — its module carries `replace` directives, so
  `go install` refuses to work with it.
- **Tailscale** (`libtailscaled.so`, opt-in via `TAILSCALE=1`): runs
  `tailscaled --tun=userspace-networking`, which is not a preference but the
  only option — `/dev/net/tun` is absent on a non-root device, so the kernel
  networking stack `tailscaled` normally uses cannot be opened. What still does
  not work, and is reported rather than hidden: `tailscale funnel` publishes to
  the public internet via Tailscale's infrastructure and has to be enabled on
  the tailnet by an admin from the admin console. That is an account-side
  prerequisite no app code can grant.

The tunnel starts *after* the gateway, never before: a cloudflared pointed at a
port nothing is listening on reports a healthy tunnel serving a 502, which reads
as a provider outage rather than a local one. It stops with the gateway, for the
same reason in reverse — a published URL pointing at a closed port is worse than
no URL.

## Updates and channels

The in-app updater is **not** the gateway's updater, and the difference is not a
detail. `internal/updater` on the Go side self-replaces the binary it is running
from: correct for a desktop install, impossible for an APK, whose file is owned by
the system and whose replacement has to be signed by the same key and committed
through the package installer. So the Android path is separate and shares only the
*source* — the GitHub Releases feed for this repository.

What it does:

1. Reads the feed and keeps the newest release carrying an `android-arm64.apk`
   asset that passes the channel filter.
2. Fetches that release's `SHA256SUMS.txt` — lazily, only once a real update is
   on offer, because it is a separate request per release.
3. Verifies the downloaded APK's digest **before** creating the install session.
   A release with no checksum is refused rather than installed unverified,
   matching the Go updater's rule for the same reason.
4. Hands the file to `PackageInstaller`, which shows its own confirmation. The
   install is never silent: a new APK restarts the gateway and drops every
   in-flight stream.

**Channels** are a filter over the release feed, not a second manifest. The Go
side already encodes the distinction in its version string — `1.9.15-exp.16` is
experimental, `1.9.14` is stable — so a channel switch changes which releases are
considered rather than which file is read. `stable` rejects any version
containing `-exp`; `experimental` accepts both. An unrecognised channel value
falls back to the conservative answer, because a typo in the stored value must not
start offering experimental builds to someone who asked for stable.

The version compared against is `BuildConfig.GATEWAY_VERSION`, read from the
repository's `VERSION` file at build time — the same value the Go binary embeds.
Using the package's `versionName` instead would compare a Gradle string against a
release tag and disagree by design.

22 unit tests (`android/app/src/test/`) pin the two pieces that are pure logic and
invisible at runtime: the channel filter, and the numeric version compare. Both
are easy to get subtly wrong in a way that only shows up when a release actually
ships — a lexicographic compare says `1.9.10` is older than `1.9.9`, and a channel
filter that forgets the `-exp` marker offers experimental builds to an operator
who asked for stable. The tests also cover the release-feed parser against both
the compact and the pretty-printed JSON shapes GitHub returns, including a release
whose `body` contains an escaped quote and a newline.

## Build

```bash
make web-build                 # the Go binary embeds web/dist at compile time
scripts/build-android.sh       # debug APK (default)
scripts/build-android.sh --release
```

Requirements: JDK 17, Android SDK (platform 34 + build-tools 34.0.0), and
`ANDROID_HOME` pointing at the SDK. The script sets `CGO_ENABLED=0 GOOS=android
GOARCH=arm64` for the Go stage and then runs `gradlew assembleDebug`.

`compileSdk` is 34 because `androidx.core:core-ktx:1.12` refuses to compile
against anything older; `minSdk` stays 29. `targetSdk` is 34 as well, which is
what makes `FOREGROUND_SERVICE_DATA_SYNC` mandatory — the service declares
`foregroundServiceType="dataSync"` and API 34 rejects the install without the
matching permission, so it is a hard error, not a warning.

`./gradlew lintDebug` reports 0 errors and 16 warnings (mostly the missing
`roundIcon`, which is optional).

## Install and verify

```bash
adb install -r android/app/build/outputs/apk/debug/app-debug.apk
adb shell am start -n com.ninerouter.go/.MainActivity
scripts/verify-android.sh      # proves the child process and the HTTP listener
```

## How it works

The gateway is a stock arm64 build of the same Go binary that runs on the
server. It is shipped as `jniLibs/arm64-v8a/lib9router.so`, which the installer
extracts into `nativeLibraryDir`, and `GatewayService` launches it from there as
a child process with stdin closed. That last detail matters: the Go entry point
checks whether stdin is a terminal and shows an interactive menu when it is, so
a child whose stdin is a pipe reads EOF on that menu and boots the server
instead. Closing stdin is what makes the Android launch behave like the
service-unit launch.

**Why `jniLibs` and not `assets/` — the finding that shaped this.** The first
attempt shipped the binary in `assets/`, extracted it to `filesDir`, and
`chmod`ed it `0750`. It failed with:

```
java.io.IOException: Cannot run program "/data/user/0/com.ninerouter.go/files/9router-go"
  (in directory ".../files/data"): error=13, Permission denied
```

The file was present, 40894758 bytes, mode `0750`, and the very same bytes ran
fine when started from `/data/local/tmp` and from a `run-as` shell. The cause is
W^X: Android 10 refuses `exec()` of a file in the app's home directory, and
`Os.chmod` cannot grant it. `nativeLibraryDir` is the one path an app may
execute, which is why the binary is a `.so` in `jniLibs`.

**Second trap, same destination.** Moving to `jniLibs` was not enough on its
own: modern AGP defaults `extractNativeLibs` to `false`, mapping the library
straight out of the APK and leaving `nativeLibraryDir` an empty directory. The
app then failed with `gateway library missing from
nativeLibraryDir=/data/app/.../lib/arm64`. `packagingOptions {
jniLibs.useLegacyPackaging = true }` forces the extraction — the library is
*executed*, not `dlopen()`ed, so it has to exist as a real file.

The service is a foreground service with type `dataSync`, which is what keeps
the gateway alive when the screen turns off. Without it Android's Doze kills
the process within minutes.

Three environment variables carry the configuration:

- `DATA_DIR` → `filesDir/data`, so the SQLite database and the JWT secret stay
  in app-private storage;
- `HOST=127.0.0.1` and `PORT=20130` → the listener is loopback-only, which is
  what the network security config permits;
- `LOG_FILE` → `filesDir/gateway.log`, readable with `adb shell run-as`.

**Stop goes through `POST /api/version/shutdown` with the derived CLI token**,
not a signal. Android's `java.lang.Process` exposes no `pid()` for a child, so
`Os.kill` cannot be aimed at it, and `destroy()` sends SIGKILL, which cuts a
SQLite write mid-transaction. The token is
`sha256(machineId + "9r-cli-auth" + cliSecret).hex[:16]`, derived in Kotlin from
the two files the gateway itself writes under `DATA_DIR`;
`internal/auth/clitoken_android_parity_test.go` pins the Go side of that
derivation so the two cannot drift.

## Known limits

- **arm64 only.** 32-bit ARM needs cgo, which breaks the portable-binary
  guarantee. `abiFilters` in `app/build.gradle` is not set, so the APK is
  universal by manifest and will simply fail to extract on an ARMv7 device.
- **No self-update.** The updater looks for `android_arm64` release assets that
  the release workflow does not publish. Updates ship as a new APK.
- **No systemd/cron autostart.** The `service install` subcommands have no
  Android equivalent; the foreground service is the mechanism.
- **DNS is broken in an `adb shell`.** `/etc/resolv.conf` is absent there and
  lookups go to `[::1]:53` and fail. Upstream provider calls must therefore be
  tested from inside the app, not from `adb shell`. This is a shell-context
  limit, not an Android one.
- **Ports below 1024 are refused.** A non-root process cannot bind them.

## Why not gomobile

`gomobile bind` would put the gateway in-process and remove the child-process
layer, but it requires turning `cmd/9router-go/main.go` from a urfave/cli app
into a callable library, and the fx graph would need a clean stop path. The
child-process approach needs none of that: the same binary still builds for
Linux, macOS and Windows, and the APK is a supervisor rather than a rewrite.
