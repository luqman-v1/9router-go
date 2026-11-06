package go.ninerouter.app

import android.content.Context
import android.util.Log
import java.io.File
import java.io.IOException

/**
 * Moves a gateway installation from one data directory to another.
 *
 * Why this exists: switching the active folder used to start the gateway against
 * an empty one, and the dashboard came back with no providers, no API keys and
 * no usage history. Nothing was deleted - the data was still in the old folder -
 * but from the operator's side it had vanished, and there was no way back to it
 * that did not involve knowing which folder to re-pick. Switching folders is
 * therefore a *move*, not a change of pointer.
 *
 * The gateway is stopped before this runs and restarted after it, by the caller.
 * Copying a live SQLite database is the one thing that must not be done here: the
 * `-wal` and `-shm` sidecars are part of the database's current state, and a
 * half-applied write-ahead log produces a file that opens but is corrupt.
 */
object DataDirMigrator {

    private const val TAG = "DataDirMigrator"

    /**
     * Files that belong to the installation and must move with it.
     *
     * `db/` holds the SQLite database and its WAL sidecars. `machine-id` and
     * `auth/` hold the two files the gateway derives its CLI token from - if
     * they do not move, the destination derives a *different* token and every
     * authenticated request against the new folder fails. `uploads/` holds
     * operator-supplied assets referenced by URL from the database.
     *
     * Everything else is left where it is. In particular `run/` is deliberately
     * not moved: a pid file and a log describing a process that no longer exists
     * would make the next start believe a daemon is already running.
     */
    private val MOVABLE = listOf("db", "machine-id", "auth", "uploads")

    /** The outcome of a move, so the caller can tell the operator what happened. */
    sealed interface Result {
        /** Everything moved, and the destination is a complete installation. */
        data object Moved : Result
        /** Nothing to move - the source had no database yet. */
        data object NothingToMove : Result
        /** The move failed; the source is left untouched. */
        data class Failed(val reason: String) : Result
    }

    /**
     * Copies the installation at [from] to [to].
     *
     * Copy rather than move, and deliberately so. A move that fails halfway
     * (SD card pulled, storage full, app killed) leaves the destination missing
     * files and the source already gone. A copy that fails halfway leaves the
     * source intact, so the operator can retry or switch back, and the caller
     * removes the source only once the copy is complete.
     *
     * Returns [Result.Failed] rather than throwing: the caller is a UI path and
     * needs a sentence, not a stack trace.
     */
    fun migrate(from: File, to: File): Result {
        if (from == to) return Result.Moved
        val sourceDb = File(from, "db")
        val moved = mutableListOf<String>()
        try {
            if (!sourceDb.isDirectory) {
                // A folder that was picked but never used. There is nothing to
                // carry over, and saying so is better than silently creating an
                // empty installation that looks like a fresh one.
                return Result.NothingToMove
            }
            to.mkdirs()
            MOVABLE.forEach { name ->
                val src = File(from, name)
                if (src.exists()) {
                    copyTree(src, File(to, name))
                    moved += name
                }
            }
            if (moved.none { it == "db" }) return Result.NothingToMove
            return Result.Moved
        } catch (e: IOException) {
            Log.e(TAG, "migrate $from -> $to failed after $moved", e)
            // Best-effort rollback: the destination is an installation this run
            // created, and leaving a partial one behind would make the next
            // start open a database that is missing tables.
            runCatching { to.deleteRecursively() }
            return Result.Failed(e.message ?: e.javaClass.simpleName)
        }
    }

    /**
     * Recursive copy that creates parent directories.
     *
     * `File.copyRecursively` would do, but it swallows failures on individual
     * files and reports only that *something* failed, which is not enough to
     * tell the operator which part of the installation is incomplete. Walking
     * the tree and copying file by file keeps the failure specific.
     */
    private fun copyTree(src: File, dest: File) {
        if (src.isDirectory) {
            dest.mkdirs()
            src.listFiles()?.forEach { child ->
                copyTree(child, File(dest, child.name))
            }
        } else {
            src.copyTo(dest, overwrite = true)
        }
    }

    /**
     * The destination a switch would create, before anything is written.
     *
     * Used by the UI to warn the operator that a move is about to happen, and
     * by tests to assert the source is untouched on failure.
     */
    fun wouldMove(context: Context, from: File, to: File): Boolean =
        from != to && File(from, "db").isDirectory

    /** True when [dir] looks like an installation the gateway has already used. */
    fun hasInstallation(dir: File): Boolean = File(dir, "db").isDirectory
}
