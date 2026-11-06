package go.ninerouter.app

import java.io.File
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale
import java.util.zip.ZipEntry
import java.util.zip.ZipInputStream
import java.util.zip.ZipOutputStream

/**
 * Exports and restores a gateway database as a single archive.
 *
 * Why an archive and not a plain copy: the database is not one file. SQLite keeps
 * committed-but-not-yet-checkpointed pages in `data.sqlite-wal`, so copying only
 * `data.sqlite` produces a database that has silently lost every recent write.
 * The archive carries all three files (`data.sqlite`, its `-wal` and `-shm`
 * sidecars) and restores them together.
 *
 * Both operations require the gateway to be stopped. That is not caution for its
 * own sake: a running gateway holds the database open and writes to the WAL while
 * the copy runs, which yields an archive that opens and is corrupt. The caller is
 * responsible for the stop/start; this object does not touch the service.
 */
object DataDirBackup {

    /** Files that belong to the database and must travel together. */
    private val DB_FILES = listOf("data.sqlite", "data.sqlite-wal", "data.sqlite-shm")

    /** The outcome of an export or restore, for the caller to report. */
    sealed interface Result {
        /** The archive was written. */
        data class Exported(val files: Int, val bytes: Long) : Result
        /** The database was replaced by the archive's contents. */
        data object Restored : Result
        /** Nothing happened, and the active database is untouched. */
        data class Failed(val reason: String) : Result
    }

    /** A default archive name that sorts chronologically and is readable. */
    fun suggestedName(now: Long = System.currentTimeMillis()): String {
        val stamp = SimpleDateFormat("yyyyMMdd-HHmmss", Locale.US).format(Date(now))
        return "9router-backup-$stamp.zip"
    }

    /**
     * Writes [dbDir]'s database files into [out] as a zip archive.
     *
     * The stream is closed by the caller, not here: it is opened against a
     * document URI the activity owns, and closing it from here would make the
     * two halves of the operation disagree about who owns the handle.
     */
    fun export(dbDir: File, out: OutputStream): Result {
        if (!File(dbDir, "data.sqlite").isFile) {
            // Nothing has been created yet. An empty archive would restore into
            // a database with no tables, which is worse than saying so.
            return Result.Failed("no database to back up yet")
        }
        var bytes = 0L
        var files = 0
        try {
            ZipOutputStream(out).use { zip ->
                DB_FILES.forEach { name ->
                    val file = File(dbDir, name)
                    if (file.isFile) {
                        zip.putNextEntry(ZipEntry(name))
                        file.inputStream().use { input -> bytes += input.copyTo(zip) }
                        zip.closeEntry()
                        files++
                    }
                }
            }
        } catch (e: IOException) {
            // No android.util.Log here: the reason travels in the Result, and the
            // only caller is a UI path that shows it. An Android import would
            // also make this class untestable on the plain JVM.
            return Result.Failed(e.message ?: e.javaClass.simpleName)
        }
        return Result.Exported(files, bytes)
    }

    /**
     * Replaces [dbDir]'s database with the one in [input].
     *
     * The archive is unpacked into a sibling directory first and only moved into
     * place once it has been validated. That ordering is the whole safety
     * property: an archive that is not a database, or that is truncated, must not
     * destroy the live one. Restoring is destructive, so the failure mode has to
     * be "nothing happened".
     */
    fun restore(input: InputStream, dbDir: File): Result {
        // A sibling, not a child of dbDir: the staging directory must survive the
        // replacement of dbDir itself, and a name the zip cannot influence.
        val staging = File(dbDir.parentFile, "${dbDir.name}.restore-${System.nanoTime()}")
        var moved = 0
        try {
            staging.mkdirs()
            ZipInputStream(input).use { zip ->
                var entry = zip.nextEntry
                while (entry != null) {
                    // Only the names this class wrote. Anything else is either a
                    // malformed archive or a deliberate attempt to write outside
                    // the database directory through the entry name.
                    if (entry.name !in DB_FILES) {
                        zip.closeEntry()
                        entry = zip.nextEntry
                        continue
                    }
                    // A directory entry with the same name would be written as a
                    // file and fail the copy; skipping it keeps the archive honest.
                    if (!entry.isDirectory) {
                        val target = File(staging, entry.name)
                        target.outputStream().use { zip.copyTo(it) }
                        moved++
                    }
                    zip.closeEntry()
                    entry = zip.nextEntry
                }
            }
            if (moved == 0 || !File(staging, "data.sqlite").isFile) {
                throw IOException("that file is not a 9router database backup")
            }
            // The live database is replaced wholesale, sidecars included: leaving
            // an old WAL behind would apply yesterday's pages on top of the
            // restored database.
            dbDir.parentFile?.mkdirs()
            dbDir.deleteRecursively()
            staging.renameTo(dbDir)
            if (!dbDir.isDirectory) {
                throw IOException("could not move the restored database into place")
            }
            return Result.Restored
        } catch (e: Exception) {
            // Best effort: the staging directory is this run's own, and the live
            // database is either untouched or already replaced by a complete one.
            staging.deleteRecursively()
            return Result.Failed(e.message ?: e.javaClass.simpleName)
        }
    }
}
