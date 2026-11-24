package go.ninerouter.app

import android.content.Context
import java.io.File
import java.io.FileOutputStream
import java.security.MessageDigest
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import okhttp3.OkHttpClient
import okhttp3.Request

/**
 * Replaces the gateway binary in place, without installing a new APK.
 *
 * This is not the APK updater and does not overlap with it. [InAppUpdater]
 * replaces the whole app: it is the only way to ship new Kotlin, new layouts,
 * or a new icon, and it goes through the package installer because a signed APK
 * is the unit Android installs. This class replaces one file inside the app's
 * own data directory, which is the unit the gateway is started from, so it can
 * take effect without the operator touching a system dialog.
 *
 * The split exists because the two have different blast radii. A new APK drops
 * every in-flight stream and re-creates the WebView, so it is offered with the
 * release notes in front of the operator. A new gateway binary is the same
 * code the APK would have shipped, arriving by a path that does not disturb
 * anything else, so it is applied as soon as it verifies.
 *
 * ## Where the binary comes from and where it goes
 *
 * The APK ships the gateway as `lib9router.so` in `nativeLibraryDir`, which the
 * installer extracted and which the system mounts read-only. That file cannot
 * be replaced while the app is installed, so the writable copy this class
 * maintains lives at `<DATA_DIR>/bin/lib9router.so`, and [GatewayBinary] prefers
 * it over the bundled one when it exists. The gateway itself resolves the same
 * path when it self-updates (`internal/updater.resolveSelfUpdateTarget`), so an
 * update applied by either side lands where the other one looks.
 *
 * ## Why the checksum is not optional
 *
 * The binary is executed by this process, so a download that is corrupted, or
 * that was answered by something other than GitHub, is arbitrary code execution
 * with the app's permissions. Every asset is verified against the digest in the
 * release's `SHA256SUMS.txt` before it is written to its final name, and a
 * mismatch deletes the file and reports the failure. There is no path that
 * installs an unverified binary.
 */
class GatewayBinaryUpdater(private val context: Context) {

    /**
     * What a check found.
     *
     * [Unsupported] is distinct from [Failed] because it is not an error: a
     * release that ships no Android binary is a release this device cannot
     * take, and reporting it as a failure would send the operator looking for a
     * problem that is not theirs.
     */
    sealed class Check {
        /** The installed binary matches the newest release. */
        data object UpToDate : Check()

        /** A newer binary exists. */
        data class Available(
            val version: String,
            val downloadUrl: String,
            val sha256: String?,
            val sizeBytes: Long,
        ) : Check()

        /** The newest release on this channel has no Android gateway asset. */
        data class Unsupported(val channel: String, val newestOnChannel: String) : Check()

        data class Failed(val reason: String) : Check()
    }

    private val client = OkHttpClient()

    private val updateConfig = UpdateConfig(context)

    /** ABI of the binary this install can run, or null when there is none. */
    private val arch: String? = GatewayBinary.assetArch()

    /**
     * The newest gateway binary for this channel and ABI, if there is one.
     *
     * ## Why this does not need a release with an APK
     *
     * The point of this path is to ship a new gateway between APK releases, so
     * it must not depend on the APK feed at all:
     *
     * - candidates are filtered by the operator's channel only, and a release
     *   that ships no APK is a perfectly good candidate as long as it carries
     *   `9router-go-android-<abi>`;
     * - ordering is by version ([InAppUpdater.compare]), newest first, so an
     *   experimental `.13` on one base is newer than `.9`;
     * - the version compared against is the one actually installed
     *   ([installedVersion]), not the one baked into the APK — otherwise an
     *   operator who already updated would be offered the same build forever.
     *
     * ## When no release carries this ABI's binary
     *
     * That is a gap in the release pipeline, not a property of this device, so
     * it is reported as [Check.Unsupported] naming the newest tag on the
     * channel. The pipeline uploads the asset from `make cross` (see
     * `.github/workflows/release.yml`); before that upload existed no release
     * had ever carried it, which is why this check always reported "no Android
     * gateway binary" — the file was built locally for the APK and never
     * published.
     */
    suspend fun check(currentVersion: String): Check = withContext(Dispatchers.IO) {
        val installed = installedVersion(currentVersion)
        val channel = updateConfig.channel
        val abi = arch
            ?: return@withContext Check.Unsupported(
                channel,
                "no gateway build is published for this device's ABI",
            )
        try {
            checkReleaseFeed(installed, channel, abi)
        } catch (e: Exception) {
            Check.Failed(e.message ?: e::class.java.simpleName)
        }
    }

    /**
     * The newest release on [channel] that ships this ABI's binary.
     *
     * The candidate filter deliberately does **not** require an APK: the whole
     * point of this path is to take a gateway build that shipped without one.
     * Ordering is by [InAppUpdater.compare], and the first release that actually
     * has the asset wins — an older release with a binary beats a newer one
     * without, because the newer one cannot be installed.
     */
    private fun checkReleaseFeed(installed: String, channel: String, abi: String): Check {
        val candidates = orderedOnChannel(InAppUpdater(context).fetchReleases(), channel)
        if (candidates.isEmpty()) return Check.Failed("no releases on the $channel channel")

        val chosen = selectGatewayRelease(candidates, abi)
            ?: return Check.Unsupported(channel, candidates.first().tagName)
        val (newest, asset) = chosen
        if (!InAppUpdater.isNewer(newest.tagName, installed)) return Check.UpToDate

        // The digest is a separate download from the feed, fetched only when an
        // update is actually on offer. A release without SHA256SUMS.txt yields
        // null here, and `apply` refuses to install it.
        val checksums = fetchChecksums(newest.tagName)
        return Check.Available(
            version = newest.tagName,
            downloadUrl = asset.url,
            sha256 = checksums?.sha256For(asset.name),
            sizeBytes = asset.size,
        )
    }

    /**
     * The gateway version installed right now.
     *
     * The APK's build-time version is the starting point, because that is what
     * the bundled library is. An in-place update replaces the library, so the
     * answer changes without the APK being reinstalled — and the replacement
     * records itself at apply time, which is what keeps an already-updated
     * device from being offered the same build on every check.
     *
     * The recorded value is used only while the file it describes still exists;
     * deleting the updated copy (the fallback in the service does exactly that,
     * and calls [forgetInstalledVersion]) restores the bundled version.
     */
    fun installedVersion(bundledVersion: String): String {
        val prefs = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
        val recorded = prefs.getString(KEY_INSTALLED_VERSION, null)
        if (recorded.isNullOrBlank()) return bundledVersion
        val file = binaryFile()
        if (!file.isFile) return bundledVersion
        return recorded
    }

    private fun recordInstalledVersion(version: String) {
        context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_INSTALLED_VERSION, version)
            .apply()
    }

    /** Records that the updated binary is gone, so the bundled version is current again. */
    fun forgetInstalledVersion() {
        context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
            .edit()
            .remove(KEY_INSTALLED_VERSION)
            .apply()
    }

    /**
     * Downloads and installs the gateway binary.
     *
     * The write is staged beside the destination and renamed into place, so an
     * interrupted download can never leave a half-written binary at the path
     * the gateway starts from. The staged file is removed on any failure,
     * including the checksum one.
     *
     * The running gateway is not restarted here. Replacing a binary a process is
     * executing from is not something this can do safely, and the operator may
     * be mid-request; the caller decides when to restart, which is why the
     * result carries the fact that a restart is needed rather than performing
     * one.
     */
    suspend fun apply(update: Check.Available): Result<File> = withContext(Dispatchers.IO) {
        runCatching {
            val sha = update.sha256 ?: error("release publishes no checksum; refusing to install")
            val dir = binaryDir()
            dir.mkdirs()
            val staged = File(dir, "lib9router.so.staged")
            download(update.downloadUrl, staged, sha)
            // chmod before the rename, so the file is never executable at its
            // final path in a state that has not been verified.
            staged.setExecutable(true, false)
            staged.setReadable(true, false)
            val target = binaryFile()
            val previous = File(dir, "lib9router.so.previous")
            if (target.exists()) {
                if (!target.renameTo(previous)) error("could not move the current binary aside")
            }
            if (!staged.renameTo(target)) {
                // Put the old one back: a gateway with no binary to start from
                // is a broken install, and the previous file is the only one
                // known to work.
                previous.renameTo(target)
                error("could not install the new binary")
            }
            previous.delete()
            recordInstalledVersion(update.version)
            target
        }
    }

    /** Where the writable gateway binary lives. */
    fun binaryDir(): File = File(context.filesDir, "bin")

    /** The writable gateway binary itself. */
    fun binaryFile(): File = File(binaryDir(), "lib9router.so")

    /**
     * The gateway binary that would be started now: the writable one when it
     * exists, the bundled one otherwise.
     *
     * [GatewayBinary.resolve] reads the same precedence, and this exists so a
     * caller can show the operator which one is in play without starting the
     * gateway to find out.
     */
    fun effectiveBinary(): File = if (binaryFile().isFile) binaryFile() else GatewayBinary.resolve(context)

    private fun download(url: String, target: File, expectedSha256: String) {
        val request = Request.Builder().url(url).build()
        client.newCall(request).execute().use { response ->
            if (!response.isSuccessful) error("download failed: HTTP ${response.code}")
            val body = response.body ?: error("empty download body")
            body.byteStream().use { input ->
                FileOutputStream(target).use { output ->
                    input.copyTo(output, DEFAULT_BUFFER_SIZE)
                }
            }
            val digest = sha256(target)
            if (!digest.equals(expectedSha256, ignoreCase = true)) {
                target.delete()
                error("checksum mismatch: expected $expectedSha256, got $digest")
            }
        }
    }

    private fun sha256(file: File): String {
        val digest = MessageDigest.getInstance("SHA-256")
        file.inputStream().use { input ->
            val buffer = ByteArray(DEFAULT_BUFFER_SIZE)
            while (true) {
                val read = input.read(buffer)
                if (read < 0) break
                digest.update(buffer, 0, read)
            }
        }
        return digest.digest().joinToString("") { "%02x".format(it) }
    }

    /**
     * Downloads a release's `SHA256SUMS.txt`.
     *
     * Returns null when the release publishes none, which the caller turns into
     * a refusal rather than an unverified install.
     */
    private fun fetchChecksums(tagName: String): Release? {
        val request = Request.Builder()
            .url("https://github.com/${InAppUpdater.REPO}/releases/download/$tagName/SHA256SUMS.txt")
            .build()
        client.newCall(request).execute().use { response ->
            if (!response.isSuccessful) return null
            val body = response.body?.string() ?: return null
            return Release(tagName, null, null, checksumsBody = body)
        }
    }

    companion object {
        private const val DEFAULT_BUFFER_SIZE = 64 * 1024

        /** Where the installed-and-updated gateway version is recorded. */
        private const val PREFS = "gateway_binary"
        private const val KEY_INSTALLED_VERSION = "installed_version"

        /**
         * The releases on [channel], newest first.
         *
         * Split out from [check] so the ordering is testable without a network:
         * the feed's own order is by publish time, which is not version order
         * once an experimental rebuild of an older base is published late.
         */
        internal fun orderedOnChannel(releases: List<Release>, channel: String): List<Release> =
            releases
                .filter { channelOf(it.tagName) == channel }
                .sortedWith { a, b -> InAppUpdater.compare(b.tagName, a.tagName) }

        /**
         * The newest release on this channel that can actually be installed on
         * [abi], with the asset to install.
         *
         * No APK is required. That is the whole point of the in-place path: a
         * release carrying only `9router-go-android-<abi>` is a complete update
         * for the gateway, and requiring an APK beside it would make every
         * binary-only release invisible — which is exactly the bug this
         * replaced.
         *
         * The scan is for the *newest* usable release rather than the newest
         * release overall: a newer tag that forgot to attach the binary must not
         * hide an older tag that has one.
         */
        internal fun selectGatewayRelease(
            orderedNewestFirst: List<Release>,
            abi: String,
        ): Pair<Release, Release.Asset>? {
            for (release in orderedNewestFirst) {
                val asset = release.gatewayBinaryAsset(abi) ?: continue
                return release to asset
            }
            return null
        }

        /**
         * The release channel a version belongs to.
         *
         * Read off the `-exp` suffix rather than from a setting, because the
         * suffix is what the release feed itself is filtered on and what
         * `BuildConfig.GATEWAY_VERSION` carries: a version without it is stable,
         * and treating it as anything else would offer an experimental binary to
         * a device running a stable one.
         */
        internal fun channelOf(version: String): String =
            if (version.contains("-exp", ignoreCase = true)) "experimental" else "stable"
    }
}
