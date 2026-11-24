package go.ninerouter.app

import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageInstaller
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import okhttp3.OkHttpClient
import okhttp3.Request
import java.io.File
import java.io.FileOutputStream
import java.security.MessageDigest
import java.util.concurrent.TimeUnit

/**
 * Checks for a newer APK and installs it.
 *
 * This is not the gateway's updater. `internal/updater` on the Go side
 * self-replaces the binary it is running from, which is correct for a desktop
 * install and impossible for an APK: the running app's own file is owned by the
 * system, the new build has to be signed by the same key, and the swap has to go
 * through the package installer. So the two paths are separate on purpose.
 *
 * What is shared is the *source*: the GitHub Releases feed for this repository,
 * filtered by channel. The feed carries assets for every platform, and the one
 * this class looks for is the `android-arm64` APK. An asset that is missing is
 * reported as "no update", not as an error, because a release that ships only
 * desktop binaries is a release this device legitimately cannot take.
 */
class InAppUpdater(private val context: Context) {
    private val client = OkHttpClient.Builder()
        .connectTimeout(15, TimeUnit.SECONDS)
        .readTimeout(30, TimeUnit.SECONDS)
        .build()

    /**
     * Looks for a newer APK than the one installed.
     *
     * [currentVersion] is the version the app was built with, passed in rather
     * than read from [android.content.pm.PackageInfo] because the two disagree
     * by design: the package version is `versionName` from Gradle, while the
     * gateway's own version string is embedded in the binary and carries the
     * `-exp` suffix that marks an experimental build. The comparison has to use
     * the string the release feed is keyed on.
     */
    suspend fun check(currentVersion: String): UpdateCheck = withContext(Dispatchers.IO) {
        val config = UpdateConfig(context)
        val releases = try {
            fetchReleases()
        } catch (e: Exception) {
            AppLog.w(TAG, "release feed unreachable", e)
            return@withContext UpdateCheck.Failed("Could not reach GitHub: ${e.message}")
        }

        // Every release this channel accepts, newest first. Filtered for an
        // installable APK only after the ordering, so that a channel whose
        // releases all lack an APK can still report what the newest one was.
        //
        // Ordered by [compare] rather than by tag string: `9router-go` publishes
        // `1.9.15-exp.16` and `1.9.15-exp.9`, and a string sort puts the older
        // `.9` first — which would offer a downgrade as an update.
        val onChannel = releases
            .filter { config.accepts(it.tagName) }
            .sortedWith { a, b -> compare(b.tagName, a.tagName) }
        val latest = onChannel.firstOrNull { it.androidAsset != null }
            ?: return@withContext UpdateCheck.NoApkOnThisChannel(
                channel = config.channel,
                newestOnChannel = onChannel.firstOrNull()?.tagName ?: "(none)",
                // A release that carries a gateway binary but no APK is still
                // an update this install can take, through the in-place path.
                // Reporting it lets Settings point at the button that applies
                // it instead of telling the operator to wait for an APK.
                gatewayOnly = onChannel.firstOrNull { it.gatewayBinaryAsset() != null }?.tagName,
            )

        if (!isNewer(latest.tagName, currentVersion)) {
            return@withContext UpdateCheck.UpToDate(currentVersion)
        }

        // The digest file is a separate download, fetched only now that a real
        // update is on offer. Doing it during the feed parse would spend a
        // request on every release the operator is not going to take.
        val asset = latest.androidAsset ?: return@withContext UpdateCheck.Failed(
            "Release ${latest.tagName} reports no android-arm64 asset.",
        )
        val checksums = runCatching { fetchChecksums(latest) }.getOrNull()
        val sha256 = latest.copy(checksumsBody = checksums).sha256For(asset.name)

        UpdateCheck.Available(
            version = latest.tagName,
            notes = latest.body?.take(2000) ?: "",
            downloadUrl = asset.url,
            sizeBytes = asset.size,
            sha256 = sha256,
        )
    }

    /**
     * Downloads the release's `SHA256SUMS.txt`, or returns null when the release
     * does not publish one.
     *
     * A missing digest is not an error: [downloadAndInstall] refuses the install
     * later with a message that names the reason, which is the same outcome but
     * at the moment the operator has already agreed to it.
     */
    private fun fetchChecksums(release: Release): String? {
        val request = Request.Builder()
            .url("https://github.com/$REPO/releases/download/${release.tagName}/SHA256SUMS.txt")
            .build()
        return runCatching {
            client.newCall(request).execute().use { response ->
                if (!response.isSuccessful) return null
                response.body?.string()
            }
        }.getOrNull()
    }
    /**
     * Downloads the APK and hands it to the system installer.
     *
     * The digest is verified *before* the install session is created, not after:
     * a session created from an unverified file is an install the operator
     * consented to on the strength of a version number alone. If the release
     * carries no checksum the download is refused, matching the Go updater's
     * rule for the same reason.
     *
     * The install itself is a user action — the system shows its own
     * confirmation — so this function returns once the session is committed and
     * the confirmation is the operator's to give.
     */
    suspend fun downloadAndInstall(url: String, expectedSha256: String?): Result<Unit> =
        withContext(Dispatchers.IO) {
            runCatching {
                if (expectedSha256.isNullOrBlank()) {
                    error("release carries no checksum; refusing to install")
                }
                val apk = download(url, expectedSha256)
                installApk(apk)
            }
        }

    private fun download(url: String, expectedSha256: String): File {
        val request = Request.Builder().url(url).build()
        client.newCall(request).execute().use { response ->
            if (!response.isSuccessful) error("download failed: HTTP ${response.code}")
            val body = response.body ?: error("empty response body")
            val target = File(context.cacheDir, "update.apk")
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
            return target
        }
    }

    /**
     * Commits the APK through the package installer.
     *
     * A fresh session per install, closed immediately after the write: a session
     * left open holds the APK's bytes and blocks a second update attempt until
     * the process dies. The session name is fixed for the same reason — two
     * concurrent updates would each create a session and only one could win.
     */
    private fun installApk(apk: File) {
        val installer = context.packageManager.packageInstaller
        val params = PackageInstaller.SessionParams(
            PackageInstaller.SessionParams.MODE_FULL_INSTALL,
        ).apply {
            setSize(apk.length())
        }
        val sessionId = installer.createSession(params)
        installer.openSession(sessionId).use { session ->
            apk.inputStream().use { input ->
                session.openWrite("9router.apk", 0, apk.length()).use { output ->
                    input.copyTo(output)
                }
            }
            // The intent the system shows its confirmation from. Without it the
            // install completes silently on some builds and not at all on
            // others.
            val statusIntent = PendingIntent.getActivity(
                context,
                0,
                Intent(context, AppHostActivity::class.java),
                PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
            )
            session.commit(statusIntent.intentSender)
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

    internal fun fetchReleases(): List<Release> {
        val request = Request.Builder()
            .url("https://api.github.com/repos/$REPO/releases?per_page=20")
            .header("Accept", "application/vnd.github+json")
            .build()
        client.newCall(request).execute().use { response ->
            if (!response.isSuccessful) error("releases feed HTTP ${response.code}")
            val body = response.body?.string() ?: error("empty releases body")
            return parseReleases(body)
        }
    }

    companion object {
        private const val TAG = "InAppUpdater"

        /** The repository whose releases carry the APK. */
        const val REPO = "luqman-v1/9router-go"

        /**
         * True when [candidate] is strictly newer than [current].
         *
         * See [compare] for the ordering. This exists as the boolean form
         * because most callers only ask that question.
         */
        fun isNewer(candidate: String, current: String): Boolean =
            compare(candidate, current) > 0

        /**
         * Orders two version strings: negative, zero, positive as [a] is older
         * than, equal to, or newer than [b].
         *
         * The base is a dotted numeric compare, not a string compare: `1.9.10`
         * is newer than `1.9.9`, and a lexicographic comparison gets that
         * backwards. Everything after the first `-` is a prerelease identifier
         * ordered the way semver orders it:
         *
         * - a version with no identifier (`1.9.15`) is newer than the same base
         *   with one (`1.9.15-exp.16`), because the stable build is the one
         *   published after it;
         * - two identifiers are compared part by part, and numeric parts compare
         *   numerically — `exp.13` is newer than `exp.9`, which a plain string
         *   compare reverses.
         *
         * That second rule is what makes an experimental build updatable at all.
         * The previous implementation stripped the suffix before comparing, so
         * every `-exp.N` on one base compared equal and an operator on the
         * experimental channel was told they were up to date no matter how many
         * builds shipped.
         */
        fun compare(a: String, b: String): Int {
            val (baseA, preA) = splitVersion(a)
            val (baseB, preB) = splitVersion(b)

            val partsA = baseA.split(".")
            val partsB = baseB.split(".")
            for (i in 0 until maxOf(partsA.size, partsB.size)) {
                val na = partsA.getOrNull(i)?.toIntOrNull() ?: 0
                val nb = partsB.getOrNull(i)?.toIntOrNull() ?: 0
                if (na != nb) return if (na > nb) 1 else -1
            }

            if (preA.isEmpty() && preB.isEmpty()) return 0
            if (preA.isEmpty()) return 1
            if (preB.isEmpty()) return -1

            val tokensA = preA.split('.', '-')
            val tokensB = preB.split('.', '-')
            for (i in 0 until maxOf(tokensA.size, tokensB.size)) {
                val ta = tokensA.getOrNull(i)
                val tb = tokensB.getOrNull(i)
                // A shorter identifier that matches up to its end has lower
                // precedence: `exp` < `exp.1`.
                if (ta == null) return -1
                if (tb == null) return 1
                val numA = ta.toIntOrNull()
                val numB = tb.toIntOrNull()
                val order = when {
                    numA != null && numB != null -> numA.compareTo(numB)
                    // Numeric identifiers have lower precedence than
                    // alphanumeric ones, per semver.
                    numA != null -> -1
                    numB != null -> 1
                    else -> ta.compareTo(tb)
                }
                if (order != 0) return if (order > 0) 1 else -1
            }
            return 0
        }

        private fun splitVersion(version: String): Pair<String, String> {
            val trimmed = version.trim().removePrefix("v").removePrefix("V")
            val dash = trimmed.indexOf('-')
            return if (dash < 0) {
                trimmed to ""
            } else {
                trimmed.substring(0, dash) to trimmed.substring(dash + 1)
            }
        }
    }
}

/** What [InAppUpdater.check] found. */
sealed class UpdateCheck {
    data class Available(
        val version: String,
        val notes: String,
        val downloadUrl: String,
        val sizeBytes: Long,
        val sha256: String?,
    ) : UpdateCheck()

    data class UpToDate(val current: String) : UpdateCheck()
    /**
     * The channel has releases, and none of them carries an APK this device can
     * take.
     *
     * Reported apart from [UpToDate] because the two mean opposite things to an
     * operator: up to date is a result they can act on by doing nothing, while
     * this one is a gap in the release pipeline that no setting of theirs can
     * close. Returning "up to date" here would tell them to stop looking, on the
     * one channel where looking is the only way to find out.
     */
    data class NoApkOnThisChannel(
        val channel: String,
        val newestOnChannel: String,
        /**
         * The newest release on this channel that ships a gateway binary, when
         * there is one.
         *
         * The app cannot be replaced, but the binary can, so this is not the
         * dead end the message used to describe. Null means the channel really
         * has nothing for this install.
         */
        val gatewayOnly: String? = null,
    ) : UpdateCheck()
    data class Failed(val reason: String) : UpdateCheck()
}

/** One release from the feed, with the parts this app needs. */
internal data class Release(
    val tagName: String,
    val body: String?,
    val androidAsset: Asset?,
    /** Every asset in the release, so a caller can find one by its own rule. */
    val assets: List<Asset> = emptyList(),
    /** The raw text of the release's `SHA256SUMS.txt`, when it has one. */
    val checksumsBody: String? = null,
) {
    data class Asset(val name: String, val url: String, val size: Long)
    /**
     * The gateway binary asset for [arch], when this release carries one.
     *
     * `make cross` names these `9router-go-android-arm64` and
     * `9router-go-android-amd64`. The match is on the exact asset name rather
     * than a prefix, because the APK upload shares the `9router-go-android`
     * stem: a prefix match with a naive `.apk` exclusion still resolves the
     * wrong file the day an asset is named `9router-go-android-arm64.apk.sha`.
     *
     * The release pipeline uploads `9router-go-android-arm64` from `make cross`
     * (see `.github/workflows/release.yml`). Before that upload existed, no
     * release had ever carried it, which is why the in-place updater always
     * reported "no Android gateway binary" — the asset was built locally for
     * the APK and never published.
     */
    fun gatewayBinaryAsset(arch: String): Asset? =
        assets.firstOrNull { it.name == "9router-go-android-$arch" }

    /**
     * The first gateway binary this release carries for any ABI, when it has
     * one.
     *
     * Used only to answer "does this release have a binary-only update", so the
     * ABI does not matter: a caller that is going to install one asks
     * [gatewayBinaryAsset] with the device's own arch.
     */
    fun gatewayBinaryAsset(): Asset? =
        ARCHS.firstNotNullOfOrNull { gatewayBinaryAsset(it) }

    companion object {
        /** Every ABI `make cross` (and so the release pipeline) publishes. */
        val ARCHS = listOf("arm64", "amd64")
    }

    /**
     * The digest published for this asset, if the release carries one.
     *
     * `SHA256SUMS.txt` lists every asset's digest as `<hex>  <name>`. The lookup
     * is by exact asset name, and an absent entry yields null — which the
     * installer then refuses, rather than installing something unverified.
     */
    fun sha256For(assetName: String): String? =
        checksumsBody?.lineSequence()
            ?.mapNotNull { line ->
                val parts = line.trim().split(Regex("\\s+"), limit = 2)
                if (parts.size != 2) null else parts[1].removePrefix("*") to parts[0]
            }
            ?.toMap()
            ?.get(assetName)
}

/**
 * Parses the GitHub Releases JSON into [Release] objects.
 *
 * The split is on `"tag_name":`, not on a record boundary, because the feed's
 * exact whitespace is not something to depend on: a release whose `body` is long
 * enough to be pretty-printed by the API, or a field added between `url` and
 * `tag_name`, changes the boundary a hand-written split expects. Every field is
 * then read by regex within that release's slice of the document.
 *
 * `checksumsBody` is left null here. The digest file is a *separate* download —
 * the release feed carries its URL, not its contents — so it is fetched lazily
 * by the caller only when an update is actually being installed.
 */
internal fun parseReleases(json: String): List<Release> {
    val markers = Regex("\"tag_name\"").findAll(json).toList()
    if (markers.isEmpty()) return emptyList()

    return markers.mapIndexedNotNull { index, match ->
        // A release's slice runs to the next tag_name, or to the end of the
        // document for the last one. Without this bound the first release's
        // slice contains every later release's assets, and the "first android
        // asset" found in it belongs to whichever release happens to list one
        // first.
        val end = markers.getOrNull(index + 1)?.range?.first ?: json.length
        val chunk = json.substring(match.range.first, end)

        val tag = Regex("\"tag_name\"\\s*:\\s*\"([^\"]+)\"")
            .find(chunk)?.groupValues?.get(1) ?: return@mapIndexedNotNull null
        val body = Regex("\"body\"\\s*:\\s*\"((?:[^\"\\\\]|\\\\.)*)\"")
            .find(chunk)?.groupValues?.get(1)
            ?.let { unescapeJson(it) }
        val assets = parseAssets(chunk)
        val android = assets.firstOrNull {
            it.name.contains("android", ignoreCase = true) && it.name.endsWith(".apk")
        }
        Release(tag, body, android, assets = assets)
    }
}

/**
 * Reverses the JSON string escapes GitHub applies to a release body.
 *
 * Without this, a release note containing a quote arrives as `\"` and a newline
 * as the two characters `\` and `n` — which renders as literal `\n` in the
 * update dialog instead of a line break.
 */
private fun unescapeJson(raw: String): String {
    val out = StringBuilder(raw.length)
    var i = 0
    while (i < raw.length) {
        val c = raw[i]
        if (c == '\\' && i + 1 < raw.length) {
            when (val next = raw[i + 1]) {
                'n' -> { out.append('\n'); i += 2; continue }
                'r' -> { i += 2; continue }
                't' -> { out.append('\t'); i += 2; continue }
                '"' -> { out.append('"'); i += 2; continue }
                '\\' -> { out.append('\\'); i += 2; continue }
                '/' -> { out.append('/'); i += 2; continue }
                'u' -> {
                    // \uXXXX — the only form GitHub uses for non-ASCII.
                    if (i + 5 < raw.length) {
                        val hex = raw.substring(i + 2, i + 6)
                        hex.toIntOrNull(16)?.let { out.append(it.toChar()) }
                        i += 6
                        continue
                    }
                    out.append(next)
                    i += 2
                    continue
                }
                else -> { out.append(next); i += 2; continue }
            }
        }
        out.append(c)
        i++
    }
    return out.toString()
}

/**
 * Extracts the asset list from one release's slice of the feed.
 *
 * The split is on `"name":` within the assets array, and each asset's URL and
 * size are read by regex from the text that follows its name. A field ordering
 * that puts `name` last would break this, which is why the asset slice is
 * narrowed to the `"assets"` array first: anything outside it — including
 * another release's fields, since a release's slice runs to the next
 * `tag_name` — is not an asset.
 */
private fun parseAssets(obj: String): List<Release.Asset> {
    val assetsStart = obj.indexOf("\"assets\"")
    if (assetsStart < 0) return emptyList()
    val assetsEnd = obj.indexOf(']', assetsStart)
    val assetsBlock = if (assetsEnd < 0) obj.substring(assetsStart) else obj.substring(assetsStart, assetsEnd)

    return assetsBlock.split(Regex("\"name\""))
        .drop(1)
        .mapNotNull { asset ->
            val name = Regex("\\s*:\\s*\"([^\"]+)\"").find(asset)?.groupValues?.get(1)
                ?: return@mapNotNull null
            val url = Regex("\"browser_download_url\"\\s*:\\s*\"([^\"]+)\"")
                .find(asset)?.groupValues?.get(1) ?: return@mapNotNull null
            val size = Regex("\"size\"\\s*:\\s*(\\d+)")
                .find(asset)?.groupValues?.get(1)?.toLongOrNull() ?: 0L
            Release.Asset(name, url, size)
        }
}
