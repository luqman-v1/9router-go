package go.ninerouter.app
import android.app.Application
import android.content.ClipboardManager
import android.content.Context
import android.widget.TextView
import androidx.test.core.app.ApplicationProvider
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.Robolectric.buildActivity
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
/**
 * The copy-URL menu: what a row renders, and what a tap puts on the clipboard.
 *
 * The invariant that matters is that the two are the same string. A row that
 * shows one address and copies another is worse than no row, because the
 * operator pastes the result somewhere and only then finds out - the failure
 * lands wherever they pasted it, not in the app.
 *
 * The rows themselves are [CopyRow] values, so the rendering and usability
 * rules are asserted on the value type directly, without an activity. The
 * cases here cover the part that only exists once a view is involved: the
 * tap landing on the clipboard, and the menu closing afterwards.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class CopyUrlActivityTest {
    private fun context(): Application = ApplicationProvider.getApplicationContext()
    private fun clipText(): String? {
        val clipboard = context().getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
        val clip = clipboard.primaryClip ?: return null
        return if (clip.itemCount > 0) clip.getItemAt(0).text?.toString() else null
    }

    /** The row a live address produces, bound through the real activity. */
    private fun openWithUrl(url: String): CopyUrlActivity {
        val activity = buildActivity(CopyUrlActivity::class.java).setup().get()
        val row = CopyRow.address(context(), R.string.notif_copy_tunnel, url)
        // The same call the activity makes when a status read answers.
        activity.onRowReady(findViewById(activity, R.id.row_tunnel), row)
        return activity
    }
    private fun findViewById(activity: CopyUrlActivity, id: Int): TextView =
        activity.findViewById(id)
    private fun row(activity: CopyUrlActivity, id: Int) = findViewById(activity, id)

    /**
     * A tap copies the address the row renders.
     *
     * Read from the clipboard, not from a handler: the outcome the operator
     * depends on is what lands there.
     */
    @Test
    fun `tapping a row copies the address it shows`() {
        val url = "https://quick-tunnel-example.trycloudflare.com"
        val activity = openWithUrl(url)
        val view = row(activity, R.id.row_tunnel)
        assert(url in view.text.toString()) {
            "the row renders \"${view.text}\", which does not contain $url"
        }
        view.performClick()
        assert(clipText() == url) {
            "the clipboard holds ${clipText()}, not $url"
        }
    }

    /**
     * The menu closes once the copy has happened.
     *
     * It is a step in copying an address, not a destination: a card left open
     * over the notification panel hides the thing it was opened from.
     */
    @Test
    fun `tapping a row finishes the menu`() {
        val activity = openWithUrl("https://quick-tunnel-example.trycloudflare.com")
        row(activity, R.id.row_tunnel).performClick()
        assert(activity.isFinishing) { "the menu stayed open after the copy" }
    }

    /**
     * A row with no address is inert.
     *
     * Copying a blank string is not an operation, and a row that looks
     * actionable but does nothing is worse than one that says why: an
     * operator who taps a dead row twice concludes the feature is broken.
     * The row is bound here rather than read from the layout, because the
     * two tunnel rows are filled by a status read that this test does not
     * wait for - the rule under test is the binding's, not the read's.
     */
    @Test
    fun `a row with no address does not copy`() {
        val activity = buildActivity(CopyUrlActivity::class.java).setup().get()
        val view = activity.findViewById<TextView>(R.id.row_tunnel)
        activity.onRowReady(view, CopyRow.address(context(), R.string.notif_copy_tunnel, ""))
        assert(!view.isEnabled) {
            "the row is enabled with no address to copy"
        }
        val before = clipText()
        view.performClick()
        assert(clipText() == before) {
            "tapping a row with no address changed the clipboard"
        }
    }

    /**
     * The local row is available with no tunnel read at all.
     *
     * It is filled from [GatewayConfig.dashboardUrl] in onCreate, before any
     * status read answers, because the gateway answers on it whenever it is
     * running - and this menu is often opened to find out whether it is.
     */
    @Test
    fun `the local row copies the configured address`() {
        val activity = buildActivity(CopyUrlActivity::class.java).setup().get()
        val expected = GatewayConfig(activity).dashboardUrl()
        row(activity, R.id.row_local).performClick()
        assert(clipText() == expected) {
            "the local row copied ${clipText()}, not $expected"
        }
    }
}
