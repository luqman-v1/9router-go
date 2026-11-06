package go.ninerouter.app

import android.content.Context
import android.content.SharedPreferences
import android.net.Uri
import android.provider.DocumentsContract
import org.json.JSONArray
import org.json.JSONObject
import java.io.File

/**
 * One saved data directory.
 *
 * A location is not always a path: a folder chosen through the system picker is
 * a content URI, and the app may only reach it through the persisted tree grant
 * that came with it. [path] holds whichever form this entry was created with,
 * and [isContentUri] is what tells the two apart - the gateway process is
 * handed a real filesystem path, so a content-URI entry has to be resolved to
 * one before it can be used at all (see [resolvePath]).
 */
data class DataDirEntry(
    val id: String,
    /** A display name, always writable by the operator. */
    val label: String,
    /**
     * Either an absolute filesystem path, or a document id under a content tree.
     * Never blank for an entry that is usable.
     */
    val path: String,
    /** True when [path] is a SAF tree document id rather than a filesystem path. */
    val isContentUri: Boolean,
    /** The entry the gateway starts with. Exactly one is expected to be active. */
    val active: Boolean,
) {
    /**
     * A name for the list row, shortened so a long SAF id does not push the
     * row's other controls off the screen.
     *
     * A SAF document id is not a path an operator recognises - `raw:/storage/
     * emulated/0/Download/9router` names a grant, not a place. The last segment
     * is what they picked the folder *by*, so that is what the row shows;
     * `takeLast` alone would leave a row labelled with the tail of a URI, which
     * reads as blank.
     */
    fun displayLabel(): String = when {
        label.isNotBlank() -> label
        else -> path.substringAfterLast('/').substringAfterLast(':')
            .ifBlank { path.takeLast(48) }
    }
}

/**
 * The operator's data directories, and which one the gateway is using.
 *
 * This exists because "where does the gateway keep its database" is a question
 * with more than one answer: the default app-private folder, a second folder on
 * internal storage, and a folder the operator picked from an SD card or a
 * network share. Replacing one path with another answers it badly - the operator
 * loses the old location's data silently, and cannot say afterwards which of the
 * two folders a running gateway was actually using.
 *
 * Stored as one JSON array under a single key, the same shape and for the same
 * reason as a profile store: the set is small, and a single blob keeps the
 * read-modify-write atomic under the lock SharedPreferences already takes.
 */
class DataDirStore(context: Context) {
    private val prefs: SharedPreferences =
        context.getSharedPreferences("data_dir_store", Context.MODE_PRIVATE)

    /** Every saved location, in the order they were added. */
    fun entries(): List<DataDirEntry> {
        val raw = prefs.getString(KEY_ENTRIES, null) ?: return emptyList()
        return runCatching {
            val array = JSONArray(raw)
            (0 until array.length()).mapNotNull { i ->
                val obj = array.optJSONObject(i) ?: return@mapNotNull null
                DataDirEntry(
                    id = obj.optString("id"),
                    label = obj.optString("label"),
                    path = obj.optString("path"),
                    isContentUri = obj.optBoolean("contentUri"),
                    active = obj.optBoolean("active"),
                )
            }
        }.getOrDefault(emptyList())
    }

    /** The entry the gateway uses, or null when nothing is saved yet. */
    fun active(): DataDirEntry? = entries().firstOrNull { it.active }

    /**
     * The directory the gateway is actually using, resolved the same way
     * [GatewayService] resolves it.
     *
     * The fallback is the app-private folder, not null: on the first launch
     * nothing is saved yet, the gateway has already created its credential
     * files under `filesDir/data`, and a caller that resolved to null would
     * read an empty token from a gateway that is running fine. Every screen
     * that derives the CLI token needs this answer, so it lives here rather
     * than being repeated at each call site.
     */
    fun effectiveDir(context: Context): File =
        active()?.resolveDir(context) ?: fallbackDir(context.filesDir)

    fun add(label: String, path: String, isContentUri: Boolean): DataDirEntry {
        // A new entry becomes the active one: an operator who just picked a
        // folder means to use it. Exactly one active is maintained here so a
        // later read cannot find two and have to guess.
        val entry = DataDirEntry(
            // A random id, not a timestamp: two folders picked in the same
            // millisecond would otherwise collide, and every entry that resolves
            // by name would then have to share one directory.
            id = java.util.UUID.randomUUID().toString(),
            label = label,
            path = path,
            isContentUri = isContentUri,
            active = true,
        )
        write(entries().map { it.copy(active = false) } + entry)
        return entry
    }

    /**
     * Makes [id] the active entry.
     *
     * The previous entry is kept, not replaced: switching back to the folder the
     * gateway used before has to be one tap, and re-picking a folder the app
     * already holds a grant for is a round trip through the system picker.
     */
    fun setActive(id: String) {
        write(entries().map { if (it.id == id) it.copy(active = true) else it.copy(active = false) })
    }

    fun remove(id: String) {
        val remaining = entries().filterNot { it.id == id }
        // Removing the active entry leaves nothing active, so the first
        // remaining one takes over. Leaving it empty would silently fall back to
        // the default on the next start, which is not what the operator chose.
        val next = if (remaining.none { it.active } && remaining.isNotEmpty()) {
            listOf(remaining.first().copy(active = true)) + remaining.drop(1)
        } else {
            remaining
        }
        write(next)
    }

    private fun write(list: List<DataDirEntry>) {
        val array = JSONArray()
        list.forEach { entry ->
            array.put(
                JSONObject().apply {
                    put("id", entry.id)
                    put("label", entry.label)
                    put("path", entry.path)
                    put("contentUri", entry.isContentUri)
                    put("active", entry.active)
                },
            )
        }
        prefs.edit().putString(KEY_ENTRIES, array.toString()).apply()
    }

    internal companion object {
        const val KEY_ENTRIES = "entries"

        /**
         * The app-private directory used when the operator has picked nothing.
         *
         * Split from [effectiveDir] so the fallback itself is testable on the
         * JVM: the rule it pins - "no saved entry must still resolve, to the
         * same folder the gateway starts with" - is the invariant that broke
         * when CliToken resolved to null while GatewayService resolved to
         * `filesDir/data`, and a pure function is the only way to pin it
         * without an emulator.
         */
        internal fun fallbackDir(filesDir: File): File =
            File(filesDir, "data").apply { mkdirs() }
    }
}

/**
 * Resolves a stored entry to a directory the gateway process can open.
 *
 * This is the part that makes an SD-card or network folder usable at all, and
 * it is where an unsafe implementation would quietly hand the gateway a path it
 * cannot write to.
 *
 * A content-URI entry cannot be passed to a child process as `DATA_DIR`: the
 * grant belongs to this app's process, and the Go binary has no way to call
 * back into the content resolver. The only way to use such a folder is a
 * real filesystem path, which on Android means the app's own external storage
 * (`/sdcard/Android/data/<pkg>/...`) - a location that needs no grant, is
 * reachable from a child process, and is still app-private.
 *
 * So this function resolves content-URI entries to the app's external files dir
 * and carries the picked folder's *name* across, rather than pretending the
 * content URI is a path. That keeps the operator's intent (a folder with that
 * name) without promising a location the gateway cannot open. It returns null
 * when nothing usable can be resolved, and the caller shows that rather than
 * starting a gateway that fails on its first database open.
 */
fun DataDirEntry.resolveDir(context: Context): File? {
    if (!isContentUri) {
        val file = File(path)
        return file.takeIf { it.isDirectory || it.mkdirs() }
    }
    // The picked tree's display name is the last path segment of the document
    // id; keeping it preserves the operator's label in a location the child
    // process can actually reach.
    val name = Uri.decode(path).substringAfterLast('/').substringAfterLast(':')
        .ifBlank { "data" }
        // A volume can hold two folders with the same name - "Documents" on the
        // SD card and in Downloads - and the resolved target is a directory
        // name, so a collision would point two entries at one database. The
        // suffix makes them distinct; the operator sees it in the row's label,
        // so the mapping is not a hidden one.
        .let { disambiguate(context, it) }
    val external = context.getExternalFilesDir(null) ?: return null
    val target = File(external, name)
    return target.takeIf { it.isDirectory || target.mkdirs() }
}

/**
 * Resolves the directory name for a content-uri entry, keeping it distinct from
 * every other entry's.
 *
 * A volume can hold two folders with the same name - "Documents" on the SD card
 * and in Downloads - and the resolved target is a directory name, so a collision
 * would point two entries at one database. The suffix makes them distinct, and
 * the operator sees it in the row's label, so the mapping is not a hidden one.
 *
 * The order is what makes it work. Comparing each entry against the others'
 * *raw* names would give both of them `#2`: each sees a sibling called
 * "Documents", each renames itself, and neither notices the other did the same.
 * So the entries are ordered by id first - a stable, stored property - and the
 * first claims the plain name, the next gets `#2`, and so on. Two entries with
 * the same name on the same volume can therefore never resolve to one path.
 */
private fun DataDirEntry.disambiguate(context: Context, name: String): String {
    val ordered = runCatching {
        DataDirStore(context).entries()
            .filter { it.isContentUri }
            .sortedBy { it.id }
            .map { other ->
                other.id to
                    Uri.decode(other.path).substringAfterLast('/').substringAfterLast(':')
                        .ifBlank { "data" }
            }
    }.getOrDefault(emptyList())
    if (ordered.isEmpty()) return name
    var suffix = 0
    ordered.forEach { (otherId, otherName) ->
        if (otherName == name) suffix++
        if (otherId == id) return if (suffix <= 1) name else "$name#$suffix"
    }
    return name
}

/** The document id a picked tree was granted, for display and de-duplication. */
fun treeDocumentId(uri: Uri): String =
    runCatching { DocumentsContract.getTreeDocumentId(uri) }.getOrDefault(uri.toString())
