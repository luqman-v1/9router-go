package go.ninerouter.app

import android.app.ActivityManager
import android.content.Context
import android.os.Build
import android.os.Process
import android.os.SystemClock
import android.widget.LinearLayout
import android.widget.TextView
import java.io.File

/** Rendered for an unreadable value. A dash, not a zero - see the class doc. */
internal const val TELEMETRY_DASH = "—"

/**
 * Host telemetry, read from the process this app spawned.
 *
 * The gateway is a child of this app, so the numbers an operator wants - RSS,
 * PID, uptime, the Go runtime - are the child's own, and none of them are
 * reachable from the dashboard's REST surface. Reading them here is the only
 * route that does not add a gateway endpoint the web dashboard would then also
 * have to carry, and it is exact for the process we own: the PID comes from
 * [Process] and the memory from `/proc/<pid>/statm`, not from a name match
 * against a process list.
 *
 * Everything here is a local read, so it is cheap enough to poll - but it is
 * not free, and a phone with a 1 vCPU budget and an operator who left the
 * screen open is the case where a per-second read is a tax on battery for a
 * number nobody is watching. [sample] is therefore driven by the host screen's
 * poller only while [enabled] is true, which is the toggle the design system's
 * telemetry card carries.
 *
 * A missing value is a dash, never a zero. `/proc/<pid>/statm` can vanish
 * between the PID read and the open, and a "0 B" RSS reads as a measured value
 * that happens to be zero, which sends an operator looking for a memory leak.
 */
class TelemetrySection(
    private val context: Context,
    private val onSample: (Telemetry) -> Unit,
) {
    /**
     * One telemetry reading.
     *
     * @param rssBytes resident set size in bytes, or null when unreadable.
     * @param cpuPercent total CPU used by the process since start, as a
     *   percentage of one core, or null when the clock source is unavailable.
     * @param pid the gateway's process id, or null when it is not running.
     * @param uptimeMs wall time the gateway has been up, from the service's
     *   own start timestamp, or null when it is not running.
     */
    data class Telemetry(
        val rssBytes: Long?,
        val cpuPercent: Double?,
        val pid: Int?,
        val uptimeMs: Long?,
    )

    /** Whether the host screen should poll this section. */
    var enabled: Boolean = true

    /**
     * Reads the child process once and hands the result to [onSample].
     *
     * Called on the host screen's poller thread. The reads are two small
     * `/proc` files, so this does not need its own dispatcher; the caller
     * posts the result to the main thread.
     */
    fun sample() {
        onSample(read())
    }

    /**
     * The child's pid.
     *
     * `java.lang.Process.pid()` only exists from API 33 and this app supports
     * 29, so the field is read directly: `ProcessImpl` has carried `pid` as an
     * int field since it was written, and it is a library class that R8 does
     * not rename. The call is guarded rather than assumed - a device whose
     * implementation differs gets a null, which the host screen renders as a
     * dash, rather than a crash.
     */
    private fun pidOf(process: java.lang.Process): Int? {
        runCatching {
            val field = process.javaClass.getDeclaredField("pid")
            field.isAccessible = true
            return field.getInt(process)
        }
        return null
    }

    private fun read(): Telemetry {
        val process: java.lang.Process = GatewayService.processRef ?: return Telemetry(null, null, null, null)
        val pid = pidOf(process) ?: return Telemetry(null, null, null, null)
        val rss = readRss(pid)
        val cpu = readCpu(pid)
        val since = GatewayService.startedAt.get()
        val uptime = if (since > 0L) SystemClock.elapsedRealtime() - since else null
        return Telemetry(rss, cpu, pid, uptime)
    }

    /**
     * RSS from `/proc/<pid>/statm`, in bytes.
     *
     * The second field is the resident set in pages; the page size is the
     * kernel's, not 4096, so it is read rather than assumed. On API 26+ the
     * same number is available from [ActivityManager], but that reports the
     * app's own RSS and would be wrong for a child it does not own.
     */
    private fun readRss(pid: Int): Long? {
        val statm = runCatching { File("/proc/$pid/statm").readText() }.getOrNull() ?: return null
        val fields = statm.trim().split(Regex("\\s+"))
        if (fields.size < 2) return null
        val residentPages = fields[1].toLongOrNull() ?: return null
        return residentPages * pageSize()
    }

    private fun pageSize(): Long =
        runCatching { android.system.Os.sysconf(android.system.OsConstants._SC_PAGESIZE) }
            .getOrDefault(4096L)

    /**
     * CPU used by the child as a percentage of one core, since it started.
     *
     * `utime + stime` in clock ticks, over the process's own lifetime. This is
     * a running average rather than an instantaneous rate: a per-tick delta
     * would need two reads a fixed interval apart, and the number the
     * reference screen shows ("0.4% CPU") is a steady-state figure that a
     * lifetime average answers without a second sample.
     */
    private fun readCpu(pid: Int): Double? {
        val stat = runCatching { File("/proc/$pid/stat").readText() }.getOrNull() ?: return null
        // The comm field is parenthesised and may itself contain spaces, so
        // the split is anchored after the closing paren rather than by index.
        val afterComm = stat.substringAfter(')', "").trim()
        if (afterComm.isEmpty()) return null
        val fields = afterComm.split(Regex("\\s+"))
        // After `comm`, the stat fields are state(3) ... utime(14) stime(15).
        // fields[0] is state, so utime is index 11 and stime index 12.
        if (fields.size < 13) return null
        val utime = fields[11].toLongOrNull() ?: return null
        val stime = fields[12].toLongOrNull() ?: return null
        val startTicks = GatewayService.startedAt.get()
        if (startTicks <= 0L) return null
        val elapsedMs = SystemClock.elapsedRealtime() - startTicks
        if (elapsedMs <= 0L) return null
        val totalTicks = utime + stime
        val cpuMs = totalTicks * (1000L / clockTicks())
        return (cpuMs.toDouble() / elapsedMs.toDouble()) * 100.0
    }

    private fun clockTicks(): Long =
        runCatching { android.system.Os.sysconf(android.system.OsConstants._SC_CLK_TCK) }
            .getOrDefault(100L)

    /**
     * Paints one reading as three label/value rows in [list].
     *
     * Rows rather than three separate TextViews so the diagnostics card has
     * one row shape for both the local telemetry and the gateway's own
     * numbers: a card where the local rows and the remote rows have
     * different heights reads as two sections that happen to share a card.
     *
     * The three rows are replaced in place rather than the list being
     * cleared, because the caller adds static rows below them (the binary's
     * own version, the SQLite engine, the ABI) and a `removeAllViews` here
     * would delete those on every poll. The rows are found by their label,
     * so a caller that never added them gets three new rows.
     *
     * A null value is a dash, never a zero - see the class doc.
     */
    fun render(
        telemetry: Telemetry,
        list: LinearLayout,
        rssLabel: Int,
        cpuLabel: Int,
        pidLabel: Int,
    ) {
        upsertRow(list, rssLabel, telemetry.rssBytes?.let { formatBytes(it) } ?: TELEMETRY_DASH)
        upsertRow(list, cpuLabel, telemetry.cpuPercent?.let { String.format("%.1f%%", it) } ?: TELEMETRY_DASH)
        upsertRow(list, pidLabel, telemetry.pid?.toString() ?: TELEMETRY_DASH)
    }

    /**
     * Replaces the row carrying [label]'s text, or appends one.
     *
     * The row is identified by its label because it is the only stable part
     * of it: the value changes every second, and a row identified by index
     * would silently paint the wrong number the moment a static row is added
     * or removed above it.
     */
    private fun upsertRow(list: LinearLayout, label: Int, value: String) {
        val context = list.context
        val text = context.getString(R.string.system_row_format, context.getString(label), value)
        for (i in 0 until list.childCount) {
            val child = list.getChildAt(i)
            if (child is TextView && child.text?.startsWith(context.getString(label)) == true) {
                child.text = text
                return
            }
        }
        addRow(list, label, value)
    }

    private fun addRow(list: LinearLayout, label: Int, value: String) {
        val context = list.context
        val row = TextView(context).apply {
            text = context.getString(R.string.system_row_format, context.getString(label), value)
            setTextAppearance(com.google.android.material.R.style.TextAppearance_Material3_BodyMedium)
            val pad = (12 * context.resources.displayMetrics.density).toInt()
            setPadding(0, pad / 2, 0, pad / 2)
        }
        list.addView(row)
    }

    private fun formatBytes(bytes: Long): String {
        val mb = bytes.toDouble() / (1024 * 1024)
        return if (mb < 10) String.format("%.1f MB", mb) else String.format("%.0f MB", mb)
    }

    /**
     * The device's own CPU ABI, for the diagnostics row. Read from the build
     * fingerprint rather than from a native-library directory, because the
     * report is about the device, not about this app's packaging.
     */
    fun abi(): String = Build.SUPPORTED_ABIS.firstOrNull() ?: Build.CPU_ABI ?: "unknown"

    /** The app's own memory, for the battery-saver hint. PSS in bytes. */
    fun appRssBytes(): Long {
        val manager = context.getSystemService(Context.ACTIVITY_SERVICE) as ActivityManager
        return runCatching {
            val stats = manager.getProcessMemoryInfo(intArrayOf(Process.myPid()))
            // totalPss is in KB.
            stats.firstOrNull()?.totalPss?.times(1024L) ?: 0L
        }.getOrDefault(0L)
    }
}
