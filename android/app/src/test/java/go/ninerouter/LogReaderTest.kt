package go.ninerouter.app

import java.io.File
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Covers reading the gateway's log for display.
 *
 * The properties that matter are the ones a phone depends on: a bounded read of
 * a large file, a tail rather than a head, and the fragment produced by cutting
 * mid-line being dropped rather than shown as a corrupt entry.
 *
 * No Android types are involved, so this runs as a plain JVM test.
 */
class LogReaderTest {

    private fun dir(tag: String): File =
        File(System.getProperty("java.io.tmpdir"), "logreader-$tag-${System.nanoTime()}").apply { mkdirs() }

    @Test
    fun `a missing log reads as empty rather than failing`() {
        // A gateway that has never started has no log. That is a state the screen
        // renders, not an error to report.
        assertTrue(LogReader.tail(dir("missing")).isEmpty())
        assertFalse(LogReader.hasLog(dir("missing")))
    }

    @Test
    fun `an empty log reads as empty`() {
        val files = dir("empty")
        LogReader.logFile(files).writeText("")

        assertTrue(LogReader.tail(files).isEmpty())
        assertFalse("an empty file is not a log to show", LogReader.hasLog(files))
    }

    @Test
    fun `a small log is read whole, in order`() {
        val files = dir("small")
        LogReader.logFile(files).writeText(
            "2026/11/02 18:00:13 [config] token savers — rtk=true\n" +
                "2026/11/02 18:00:14 [autoping] scheduler started\n",
        )

        val lines = LogReader.tail(files)

        assertEquals(2, lines.size)
        assertTrue(lines[0].endsWith("rtk=true"))
        assertTrue(lines[1].endsWith("scheduler started"))
    }

    @Test
    fun `a large log is read from its tail, not its head`() {
        val files = dir("large")
        // Well past the 128 KiB cap, so the read has to start past the beginning.
        val sb = StringBuilder()
        for (i in 1..20000) {
            sb.append("2026/11/02 18:00:00 [config] filler line $i\n")
        }
        sb.append("2026/11/02 19:00:00 ERR the last line an operator needs\n")
        LogReader.logFile(files).writeText(sb.toString())

        val lines = LogReader.tail(files)

        assertTrue("a capped read must not return the whole file", lines.size < 20001)
        // The point of a tail: the newest line is what the operator wants.
        assertTrue(
            "tail must include the newest line, last was ${lines.lastOrNull()}",
            lines.any { it.contains("the last line an operator needs") },
        )
        assertFalse("head lines must be dropped by a capped read", lines.any { it.contains("filler line 1\n") })
    }

    @Test
    fun `the fragment from cutting mid-line is dropped, not shown truncated`() {
        val files = dir("cut")
        val file = LogReader.logFile(files)
        // The second line is long enough that the byte cut lands inside it, so
        // a naive read returns a partial line as its first element.
        val long = "x".repeat(LogReader.TAIL_BYTES + 1000)
        file.writeText("short header line\n$long\nafter the cut\n")

        val lines = LogReader.tail(files)

        assertTrue("the complete lines after the cut must survive", lines.any { it == "after the cut" })
        assertFalse(
            "no line may be the truncated head of the long line",
            lines.any { it.isNotEmpty() && it != "after the cut" && long.startsWith(it) && it.length < long.length },
        )
    }

    @Test
    fun `a formatted line separates level from message`() {
        val files = dir("format")
        LogReader.logFile(files).writeText(
            "2026/11/02 18:00:13 WRN [vault] no master key configured\n" +
                "2026/11/02 18:00:13 [config] token savers — rtk=true\n",
        )

        val formatted = LogReader.formatted(files)

        assertEquals("WRN", formatted[0].level)
        assertTrue(formatted[0].message.contains("no master key"))
        assertTrue("the [config] tag is part of the message", formatted[1].message.contains("[config]"))
    }

    @Test
    fun `a line without a level still renders its message`() {
        val files = dir("nolevel")
        // The gateway's own shape for a line that carries no level: date, time,
        // then straight into the [tag]. Parsing a level out of this would label
        // the tag as the level.
        LogReader.logFile(files).writeText("2026/11/02 18:00:13 [config] token savers\n")

        val formatted = LogReader.formatted(files)

        assertEquals("a [config] line has no level field", "", formatted[0].level)
        assertTrue(formatted[0].message.contains("[config]"))
    }
}
