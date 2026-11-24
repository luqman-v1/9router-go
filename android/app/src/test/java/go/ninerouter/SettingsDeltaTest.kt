package go.ninerouter.app
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
/**
 * Covers the delta rule the settings screen's save bar and save body share.
 *
 * The property that matters is that an untouched screen produces no delta: a
 * dropdown whose stored value is unset shows its first option as a display
 * default, and comparing that default against the `null` it stands for is what
 * used to put the save bar up before the operator had touched anything.
 *
 * No Android types are involved, so this runs as a plain JVM test.
 */
class SettingsDeltaTest {
    private val initials = mapOf<String, Any?>(
        "rtkEnabled" to true,
        "rtkMode" to "balanced",
        "authMode" to null,
        "retentionDays" to 30,
    )
    private fun current(vararg pairs: Pair<String, Any?>) = listOf(*pairs)

    @Test
    fun `an untouched screen has no delta`() {
        val delta = deltaOf(
            current(
                "rtkEnabled" to true,
                "rtkMode" to "balanced",
                "authMode" to null,
                "retentionDays" to 30,
            ),
            initials,
        )
        assertTrue(delta.isEmpty())
    }

    /**
     * The display default. `authMode` is stored `null` and the dropdown shows
     * its first option, so both the build-time snapshot and the current read
     * see "password". Comparing them produces no delta - the gap to the `null`
     * the value stands for is never consulted, which is the whole point.
     */
    @Test
    fun `a dropdown display default over an unset value is not a delta`() {
        val shownInitially = mapOf<String, Any?>(
            "rtkEnabled" to true,
            "rtkMode" to "balanced",
            "authMode" to "password",
            "retentionDays" to 30,
        )
        val delta = deltaOf(
            current("authMode" to "password"),
            shownInitially,
        )
        assertTrue(delta.isEmpty())
    }

    @Test
    fun `a real edit is in the delta`() {
        val delta = deltaOf(current("retentionDays" to 90), initials)
        assertEquals(mapOf("retentionDays" to 90), delta)
    }

    @Test
    fun `clearing a set field is a delta`() {
        val delta = deltaOf(current("rtkMode" to null), initials)
        assertEquals(mapOf("rtkMode" to null), delta)
    }

    @Test
    fun `only the changed fields are in the delta`() {
        val delta = deltaOf(
            current(
                "rtkEnabled" to false,
                "rtkMode" to "balanced",
                "retentionDays" to 90,
            ),
            initials,
        )
        assertEquals(setOf("rtkEnabled", "retentionDays"), delta.keys)
    }

    @Test
    fun `the delta keeps the order the rows were built in`() {
        val delta = deltaOf(
            current(
                "retentionDays" to 90,
                "rtkEnabled" to false,
            ),
            initials,
        )
        assertEquals(listOf("retentionDays", "rtkEnabled"), delta.keys.toList())
    }

    /**
     * A field the screen does not render must not be invented into the delta:
     * the store writes the delta on top of the stored row, so a key with no
     * editor would be sent as `null` and wipe a setting nobody touched.
     */
    @Test
    fun `an unrendered field is never in the delta`() {
        val delta = deltaOf(
            current("rtkEnabled" to true, "rtkMode" to "aggressive"),
            initials,
        )
        assertFalse(delta.containsKey("headroomTimeoutMs"))
    }

    @Test
    fun `an empty screen has no delta`() {
        assertTrue(deltaOf(emptyList(), initials).isEmpty())
    }
}
