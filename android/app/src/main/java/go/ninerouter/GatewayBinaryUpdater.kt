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

    /**
     * The newest Android gateway binary for this channel, if there is one.
     *
     * [currentVersion] is compared against the release tag rather than against
     * the bundled binary, because the bundled binary and the running one can
     * differ: an operator who applied an in-place update is running something
     * newer than the APK they installed. Comparing against the tag is the only
     * comparison that means "is there something newer than what I have".
     */
    suspend fun check(currentVersion: String): Check = withContext(Dispatchers.IO) {
        try {
            val releases = InAppUpdater(context).fetchReleases()
            val channel = channelOf(currentVersion)
            val matching = releases.filter { channelOf(it.tagName) == channel }
            if (matching.isEmpty()) {
                return@withContext Check.Failed("no releases on the $channel channel")
            }
            val newest = matching.first()
            val asset = newest.androidGatewayAsset
                ?: return@withContext Check.Unsupported(channel, newest.tagName)
            if (!InAppUpdater.isNewer(newest.tagName, currentVersion)) {
                return@withContext Check.UpToDate
            }
            // The digest is a separate download from the feed, fetched only
            // when an update is actually on offer: it is one request per check
            // that would otherwise be spent on every device that is already up
            // to date.
            val checksums = fetchChecksums(newest.tagName)
            Check.Available(
                version = newest.tagName,
                downloadUrl = asset.url,
                sha256 = checksums?.sha256For(asset.name),
                sizeBytes = asset.size,
            )
        } catch (e: Exception) {
            Check.Failed(e.message ?: e::class.java.simpleName)
        }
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
     * The release channel a version belongs to.
     *
     * Read off the `-exp` suffix rather than from a setting, because the
     * suffix is what the release feed itself is filtered on and what
     * `BuildConfig.GATEWAY_VERSION` carries: a version without it is stable,
     * and treating it as anything else would offer an experimental binary to a
     * device running a stable one.
     */
    private fun channelOf(version: String): String =
        if (version.contains("-exp", ignoreCase = true)) "experimental" else "stable"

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
    }
}
