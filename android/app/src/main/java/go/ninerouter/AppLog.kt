package go.ninerouter.app

import android.util.Log
import java.io.File
import java.io.IOException
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

/**
 * The app's own log, written to a file the Logs screen can read.
 *
 * `android.util.Log` only reaches logcat, and logcat needs a USB cable and a
 * shell: the operator looking at a broken gateway on the phone they are
 * holding has neither. This mirrors every line into `app.log` next to the
 * gateway's own `gateway.log`, so the same screen that shows the gateway's
 * output shows the app's, and an export carries both.
 *
 * The gateway's log is written by the gateway itself through
 * `ProcessBuilder.Redirect.appendTo`, which the JVM owns. The app has no such
 * pipe, so the mirror is explicit: [v], [d], [i], [w] and [e] each write one
 * line to the file and forward to logcat, so the two outputs never disagree.
 *
 * Bounded the same way the gateway's log is bounded by the gateway: the file
 * is capped at [MAX_BYTES] and truncated from the front once it passes it. A
 * log that grows without limit on a phone's storage is a bug report that
 * arrives as "the phone is full".
 */
object AppLog {
    /** How much of the file to keep before trimming from the front. */
    private const val MAX_BYTES = 512 * 1024

    /** The file the app appends to. */
    fun logFile(filesDir: File): File = File(filesDir, "app.log")

    /**
     * Writes one line to the file and to logcat.
     *
     * The file write is best-effort by design: a log that throws on write
     * would turn a diagnostic into a crash, which is the one thing a log must
     * never do. The timestamp format matches the gateway's, so a line from
     * either file lines up with the other when they are read together.
     */
    private fun write(priority: Int, tag: String, message: String, error: Throwable?) {
        Log.println(priority, tag, message + (error?.let { "\n${Log.getStackTraceString(it)}" } ?: ""))
        try {
            val file = currentFile ?: return
            val stamp = SimpleDateFormat("yyyy/MM/dd HH:mm:ss", Locale.US).format(Date())
            val level = levelOf(priority)
            val body = message + (error?.let { ": $it" } ?: "")
            synchronized(this) {
                file.appendText("$stamp $level [$tag] $body\n")
                trimIfNeeded(file)
            }
        } catch (_: IOException) {
            // A full disk or a revoked directory must not take the caller down.
        }
    }

    /**
     * The file to append to, or null before [install].
     *
     * Null rather than a late-initialised field because the app can log before
     * any Activity exists: a crash in `Application.onCreate` is exactly the
     * line that needs to be readable, and it happens before there is a
     * filesDir to write it into.
     */
    @Volatile
    private var currentFile: File? = null

    /**
     * Points the writer at this app's files directory.
     *
     * Called once from `Application.onCreate`. Safe to call again: the file is
     * re-resolved, not re-created, so a re-attach after a config change keeps
     * appending to the same one.
     */
    fun install(filesDir: File) {
        currentFile = logFile(filesDir)
    }

    /** Drops the front of the file once it passes [MAX_BYTES]. */
    private fun trimIfNeeded(file: File) {
        val length = file.length()
        if (length <= MAX_BYTES) return
        try {
            // RandomAccessFile rather than readLines(): the latter reads the
            // whole file to give back its lines, which is the cost this avoids.
            val keep = (length - MAX_BYTES).coerceAtMost(length)
            java.io.RandomAccessFile(file, "rw").use { raf ->
                raf.seek(keep)
                val bytes = ByteArray((length - keep).toInt())
                raf.readFully(bytes)
                raf.seek(0)
                raf.write(bytes)
                raf.setLength(bytes.size.toLong())
            }
        } catch (_: IOException) {
            // A trim that fails leaves a large file, which is the pre-existing
            // state. It is not worth failing the write that triggered it.
        }
    }

    private fun levelOf(priority: Int): String = when (priority) {
        Log.ASSERT -> "ERR"
        Log.ERROR -> "ERR"
        Log.WARN -> "WRN"
        Log.INFO -> "INF"
        Log.DEBUG -> "DBG"
        else -> "DBG"
    }

    /** Verbose: forward only, because logcat is the audience. */
    fun v(tag: String, message: String): Unit = write(Log.VERBOSE, tag, message, null)

    /** Debug: forward only, because logcat is the audience. */
    fun d(tag: String, message: String): Unit = write(Log.DEBUG, tag, message, null)

    /** Info: written, because an operator reads this one. */
    fun i(tag: String, message: String): Unit = write(Log.INFO, tag, message, null)

    /** Warning, with a cause. */
    fun w(tag: String, message: String, error: Throwable? = null): Unit =
        write(Log.WARN, tag, message, error)

    /** Error, with a cause. */
    fun e(tag: String, message: String, error: Throwable? = null): Unit =
        write(Log.ERROR, tag, message, error)
}
