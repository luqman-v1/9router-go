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
 * [CopyRow]'s rendering and usability rules.
 *
 * These are pure value tests - no activity, no inflater - because the
 * decisions they pin are the ones a wrong row makes visible to an operator:
 * what text a row shows, and whether it is tappable. The click-to-clipboard
 * half is covered in CopyUrlActivityTest.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class CopyRowTest {
    private fun row(value: String) = CopyRow.address(
        RuntimeEnvironment.getApplication(),
        R.string.notif_copy_local,
        value,
    )
    /** The label the row renders above the address. */
    private fun label() = RuntimeEnvironment.getApplication().getString(R.string.notif_copy_local)
    private fun notRunning() = RuntimeEnvironment.getApplication().getString(R.string.notif_copy_none)

    /** A live address renders label, then the address, and is tappable. */
    @Test
    fun `a live address renders and is usable`() {
        val row = row("http://127.0.0.1:20130/")
        assertTrue(row.usable)
        assertEquals("${label()}\nhttp://127.0.0.1:20130/", row.text)
    }

    /** A blank address renders the reason instead, and is not tappable. */
    @Test
    fun `a blank address is not usable and says not running`() {
        val row = row("")
        assertFalse(row.usable)
        assertEquals(label() + "\n" + notRunning(), row.text)
    }

    /** The address is verbatim - nothing is normalised, truncated or wrapped. */
    @Test
    fun `the address is rendered verbatim`() {
        val url = "https://potato-dem-dig-herself.trycloudflare.com"
        assertEquals(label() + "\n" + url, row(url).text)
    }
}
