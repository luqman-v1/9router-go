package go.ninerouter.app
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Covers the log screen's filter and search rules.
 *
 * The properties that matter are the ones an operator depends on and a
 * screenshot cannot show: that a level chip keeps its own lines and only its
 * own, that a line with no level is not silently dropped from "All", and that
 * the search matches what the screen renders rather than a different shape of
 * the same line.
 *
 * No Android types are involved, so this runs as a plain JVM test.
 */
class LogFilterTest {
    private fun line(level: String, message: String) = LogReader.LogLine(level, message)

    private val sample = listOf(
        line("ERR", "POST /v1/chat failed: 401 from provider"),
        line("WRN", "account 2 is on cooldown, rotating"),
        line("", "[config] token savers rtk=true"),
        line("INF", "GET /api/models 200 in 12ms"),
        line("DBG", "combo expansion: gpt-4o -> deepseek-chat"),
    )

    @Test
    fun `all keeps every line, including the ones with no level`() {
        // A line with no level is the gateway's own housekeeping. Hiding it
        // from "All" would hide why the gateway is behaving as it is.
        val kept = sample.filterLogs(LogLevel.ALL)
        assertEquals(5, kept.size)
        assertTrue(kept.any { it.level.isEmpty() })
    }

    @Test
    fun `a level filter keeps only its own token`() {
        val errors = sample.filterLogs(LogLevel.ERROR)
        assertEquals(1, errors.size)
        assertEquals("ERR", errors[0].level)
        assertTrue(errors[0].message.contains("401"))
    }

    @Test
    fun `a level filter excludes a line with no level`() {
        // The housekeeping line has no level to match, and guessing one for it
        // would put it under a chip the operator did not pick.
        listOf(LogLevel.ERROR, LogLevel.WARN, LogLevel.INFO, LogLevel.DEBUG).forEach { level ->
            assertFalse(
                "$level kept a line with no level",
                sample.filterLogs(level).any { it.level.isEmpty() },
            )
        }
    }

    @Test
    fun `the token each chip filters on is the gateway's own spelling`() {
        // An operator reading "WRN" in a line has to find the chip that says
        // the same word. A chip that said "Warning" would not be that.
        assertEquals("ERR", LogLevel.ERROR.token)
        assertEquals("WRN", LogLevel.WARN.token)
        assertEquals("INF", LogLevel.INFO.token)
        assertEquals("DBG", LogLevel.DEBUG.token)
    }

    @Test
    fun `an unknown level token resolves to all rather than to a wrong chip`() {
        // A level the enum does not know must not answer as one it does: a
        // future gateway level would land under a filter that is not it.
        assertEquals(LogLevel.ALL, LogLevel.of(line("FTL", "disk on fire")))
    }

    @Test
    fun `a blank query matches every line`() {
        assertEquals(sample.size, sample.filterLogs(LogLevel.ALL, "").size)
        assertEquals(sample.size, sample.filterLogs(LogLevel.ALL, "   ").size)
    }

    @Test
    fun `search is case insensitive and trims the query`() {
        // "err" typed in lowercase is the same question as "ERR" in the line.
        assertEquals(1, sample.filterLogs(LogLevel.ALL, "  err ").size)
        assertTrue(sample.filterLogs(LogLevel.ALL, "ROTATING").isNotEmpty())
    }

    @Test
    fun `search matches the level and the component, not only the message`() {
        // What an operator greps for is the bracketed component when they know
        // roughly what failed. Matching only the message would miss it.
        assertTrue(sample.filterLogs(LogLevel.ALL, "config").any { it.level.isEmpty() })
        assertTrue(sample.filterLogs(LogLevel.ALL, "vault").isEmpty())
        val combo = sample.filterLogs(LogLevel.ALL, "deepseek")
        assertEquals(1, combo.size)
        assertEquals("DBG", combo[0].level)
    }

    @Test
    fun `search matches what the screen renders`() {
        // The rendered form is what the operator sees. A search that matched a
        // different shape would find lines the screen does not show.
        val rendered = LogSearch.rendered(line("ERR", "boom"))
        assertEquals("[ERR] boom", rendered)
        assertTrue(LogSearch.matches(line("ERR", "boom"), "[ERR]"))
        assertTrue(LogSearch.matches(line("ERR", "boom"), "BOOM"))
        assertFalse(LogSearch.matches(line("ERR", "boom"), "ERRX"))
    }

    @Test
    fun `level and search compose in one pass`() {
        // Both rules together: the warn lines about rotation, and nothing else.
        val kept = sample.filterLogs(LogLevel.WARN, "rotat")
        assertEquals(1, kept.size)
        assertEquals("WRN", kept[0].level)
        assertTrue(sample.filterLogs(LogLevel.ERROR, "rotat").isEmpty())
    }

    @Test
    fun `the input order is preserved`() {
        // The screen reads newest-first; reordering here would move the line
        // the operator is looking at out from under them.
        val kept = sample.filterLogs(LogLevel.ALL)
        assertEquals(sample.map { it.message }, kept.map { it.message })
    }
}
