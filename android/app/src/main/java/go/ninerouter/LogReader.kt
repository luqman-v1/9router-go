package go.ninerouter.app

import java.io.File

/**
 * Reads the gateway's log file for display.
 *
 * The log is append-only and unbounded: a gateway that has served requests for
 * weeks writes megabytes, and reading all of it into a TextView is the one thing
 * a phone will not do. So this reads the tail by bytes rather than the head by
 * lines - the operator wants to know what just happened, not what happened at
 * first boot.
 *
 * A byte offset is the only way to take a tail without reading the whole file,
 * and the cut lands wherever it lands. The partial first line is dropped rather
 * than shown truncated, because a line beginning mid-timestamp reads as a
 * corrupt entry.
 */
object LogReader {

    /** How much of the tail to read. */
    internal const val TAIL_BYTES = 128 * 1024

    /** The file the gateway appends to. */
    fun logFile(filesDir: File): File = File(filesDir, "gateway.log")

    /** The file the app itself appends to. */
    fun appLogFile(filesDir: File): File = File(filesDir, "app.log")

    /** True when there is anything to show. */
    fun hasLog(filesDir: File): Boolean {
        val file = logFile(filesDir)
        return file.isFile && file.length() > 0L
    }

    /**
     * The last [TAIL_BYTES] of the log, as lines.
     *
     * An absent or empty log returns an empty list rather than an error: a
     * gateway that has never been started has no log, and that is a state the
     * screen has to render, not a failure to report.
     */
    fun tail(file: File): List<String> {
        if (!file.isFile) return emptyList()
        val length = file.length()
        if (length == 0L) return emptyList()

        val from = (length - TAIL_BYTES).coerceAtLeast(0L)
        // RandomAccessFile, not readLines(): the latter reads the whole file to
        // give back its lines, which is the cost this class exists to avoid.
        return java.io.RandomAccessFile(file, "r").use { raf ->
            raf.seek(from)
            val bytes = ByteArray((length - from).toInt())
            raf.readFully(bytes)
            // A cut in the middle of a multi-byte character would render as a
            // replacement glyph on the first line; decoding leniently keeps it
            // to a character rather than failing the whole read.
            val text = String(bytes, Charsets.UTF_8)
            val lines = text.split('\n')
            // Drop the first element when the read started mid-line: it is a
            // fragment, not a line.
            val start = if (from > 0L && lines.isNotEmpty()) 1 else 0
            lines.drop(start).filter { it.isNotBlank() }
        }
    }

    /**
     * The tail with the timestamp and level prefix stripped, for display.
     *
     * The line shape is `2026/11/02 18:00:13 WRN [vault] message` - the date
     * and the time are two separate space-delimited fields, and the level is
     * the third. Taking everything after the first space leaves the time in
     * front of the level, so both are removed here.
     *
     * The level is not always present: a plain `[config]` line has no level
     * field at all, and parsing one out of it would label the timestamp as the
     * level. Kept as a separate function rather than folded into [tail] so the
     * raw text stays available for a future copy/share action.
     */
    fun formatted(file: File): List<LogLine> =
        tail(file).map { line ->
            val afterDate = line.substringAfter(' ', "")
            val afterTime = afterDate.substringAfter(' ', "")
            // A level is a short uppercase token; anything else is already the
            // message, and this line simply has no level.
            val candidate = afterTime.takeWhile { it != ' ' }
            val (level, message) = if (candidate.isNotEmpty() && candidate.all { it.isUpperCase() || it.isDigit() }) {
                candidate to afterTime.removePrefix("$candidate ").trim()
            } else {
                "" to afterTime.trim()
            }
            LogLine(level, message.ifBlank { line })
        }

    /** One row of the log view. */
    data class LogLine(val level: String, val message: String)
}
