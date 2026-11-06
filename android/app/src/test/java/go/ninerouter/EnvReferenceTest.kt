package go.ninerouter.app

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

/**
 * Pins the `.env.example` parsing rules the home screen's environment
 * reference depends on.
 *
 * The parser is what turns the repo's own contract file into rows, so the
 * cases below are the ones where a wrong rule silently drops a variable an
 * operator needs: a commented-out variable (the "set this if you need it"
 * state), a value containing `=`, a heading that groups the rows under it,
 * and a file that is not there at all.
 *
 * Runs under Robolectric only because [EnvReference.groupLabelRes] returns a
 * string resource id, which is a generated constant a plain JVM test cannot
 * resolve; the parser itself needs no Android framework.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class EnvReferenceTest {
    @Test
    fun `parses a plain assignment`() {
        val rows = EnvReference.parse("PORT=20130\n")
        assertEquals(1, rows.size)
        assertEquals("PORT", rows[0].key)
        assertEquals("20130", rows[0].value)
        assertFalse(rows[0].commentedOut)
    }

    @Test
    fun `keeps a commented-out variable as a row`() {
        val rows = EnvReference.parse("# STRICT_SSL=true\n")
        assertEquals(1, rows.size)
        assertEquals("STRICT_SSL", rows[0].key)
        assertEquals("true", rows[0].value)
        assertTrue(rows[0].commentedOut)
    }

    @Test
    fun `splits at the first equals so a value may contain one`() {
        val rows = EnvReference.parse("JWT_SECRET=a=b=c\n")
        assertEquals("JWT_SECRET", rows[0].key)
        assertEquals("a=b=c", rows[0].value)
    }

    @Test
    fun `groups rows under the heading above them`() {
        val rows = EnvReference.parse(
            """
            # Required
            JWT_SECRET=change-me
            INITIAL_PASSWORD=change-me
            # Server
            PORT=20130
            """.trimIndent(),
        )
        assertEquals(3, rows.size)
        assertEquals("Required", rows[0].groupKey)
        assertEquals("Required", rows[1].groupKey)
        assertEquals("Server", rows[2].groupKey)
    }

    @Test
    fun `a blank line ends the comment block`() {
        val rows = EnvReference.parse(
            """
            # Server

            PORT=20130
            """.trimIndent(),
        )
        assertEquals(1, rows.size)
        assertEquals("Server", rows[0].groupKey)
        // The heading itself still groups what follows it.
        assertEquals("", rows[0].comment)
    }

    @Test
    fun `carries the prose above a variable as its comment`() {
        val rows = EnvReference.parse(
            """
            # Routing
            # Set to true or 1 to forbid the retry.
            STRICT_SSL=true
            """.trimIndent(),
        )
        assertEquals("Routing", rows[0].groupKey)
        assertEquals("Set to true or 1 to forbid the retry.", rows[0].comment)
    }

    @Test
    fun `a CRLF file keeps no carriage return in any field`() {
        // .env.example in this repo is CRLF. A value or heading that keeps its
        // trailing \r never matches the group mapping and lands in "Other".
        val rows = EnvReference.parse("# Required\r\nJWT_SECRET=change-me\r\n# Server\r\nPORT=20130\r\n")
        assertEquals(2, rows.size)
        assertEquals("Required", rows[0].groupKey)
        assertEquals("Server", rows[1].groupKey)
        assertEquals("change-me", rows[0].value)
        assertEquals("20130", rows[1].value)
    }

    @Test
    fun `a group heading is not the comment of the row under it`() {
        // "Outbound proxy (optional)" is the group heading for HTTP_PROXY and
        // HTTPS_PROXY, not a description of HTTP_PROXY alone. When it leaked
        // into the row, the row read as if the proxy variable itself were
        // optional rather than the group being an optional section.
        val rows = EnvReference.parse(
            """
            # Outbound proxy (optional)
            HTTP_PROXY=
            HTTPS_PROXY=
            """.trimIndent(),
        )
        assertEquals(2, rows.size)
        assertEquals("Outbound proxy (optional)", rows[0].groupKey)
        assertEquals("", rows[0].comment)
        assertEquals("", rows[1].comment)
    }

    @Test
    fun `prose after a heading becomes the first variable's comment`() {
        val rows = EnvReference.parse(
            """
            # OAuth client credentials
            # Set these to override built-in defaults.
            GITHUB_OAUTH_CLIENT_ID=
            """.trimIndent(),
        )
        assertEquals(1, rows.size)
        assertEquals("OAuth client credentials", rows[0].groupKey)
        assertEquals("Set these to override built-in defaults.", rows[0].comment)
    }

    @Test
    fun `an empty value is a row, not a skipped line`() {
        val rows = EnvReference.parse("HTTPS_PROXY=\n")
        assertEquals(1, rows.size)
        assertEquals("HTTPS_PROXY", rows[0].key)
        assertEquals("", rows[0].value)
        assertFalse(rows[0].commentedOut)
    }

    @Test
    fun `ignores lines that are not assignments`() {
        val rows = EnvReference.parse("# heading\nnot an assignment\nPORT=20130\n")
        assertEquals(1, rows.size)
        assertEquals("PORT", rows[0].key)
    }

    @Test
    fun `an empty file yields no rows`() {
        assertTrue(EnvReference.parse("").isEmpty())
    }

    @Test
    fun `maps every heading the shipped env example uses`() {
        // The headings that actually appear in .env.example. A heading that
        // falls through to "Other" is not a parse failure, but these four are
        // the ones the file groups its variables under, so they must resolve.
        assertEquals(R.string.env_group_required, EnvReference.groupLabelRes("Required"))
        assertEquals(R.string.env_group_server, EnvReference.groupLabelRes("Server"))
        assertEquals(R.string.env_group_oauth, EnvReference.groupLabelRes("OAuth client credentials"))
        assertEquals(R.string.env_group_proxy, EnvReference.groupLabelRes("Outbound proxy (optional)"))
    }

    @Test
    fun `the shipped asset parses with every heading resolving to its label`() {
        // The rows the home screen renders are parsed from the asset, not from
        // a hand-written copy, so this asserts against the file itself: a
        // heading renamed upstream must not silently fall to "Other", and the
        // variables the file ships must all arrive as rows.
        val asset = RuntimeEnvironment.getApplication().assets.open("env.example")
        val rows = EnvReference.parse(asset.bufferedReader().use { it.readText() })
        assertTrue(rows.isEmpty().not())
        val groups = rows.map { it.groupKey }.toSet()
        assertTrue("Required", groups.contains("Required"))
        assertTrue("Server", groups.contains("Server"))
        assertTrue("OAuth client credentials", groups.contains("OAuth client credentials"))
        assertTrue("Outbound proxy (optional)", groups.contains("Outbound proxy (optional)"))
        // The three the file says are required, with the values it ships.
        val required = rows.filter { it.groupKey == "Required" && !it.commentedOut }
        assertEquals(listOf("JWT_SECRET", "INITIAL_PASSWORD", "DATA_DIR"), required.map { it.key })
        // No row may carry a heading as its comment - that is the leak the
        // "Outbound proxy (optional)" row showed on the device.
        assertTrue(
            rows.none { it.comment == it.groupKey },
        )
    }
}
