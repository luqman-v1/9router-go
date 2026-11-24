package go.ninerouter.app
import android.view.View
import android.widget.RadioGroup
import androidx.appcompat.view.ContextThemeWrapper
import go.ninerouter.app.R
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
/**
 * The Cloudflare mode group holds exactly its three modes.
 *
 * Quick, named and auto are the gateway's own shapes of a Cloudflare tunnel,
 * and nothing else belongs in the group: a row that reads as a Cloudflare
 * mode while it starts something else is the bug the group's contents pin
 * down. The ids are read from the built XML, in the order it draws them, so a
 * row that drifts in - or out - fails here instead of on a device.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class ReachabilityConnectorGroupsTest {
    private fun themedContext() = ContextThemeWrapper(
        RuntimeEnvironment.getApplication(),
        R.style.AppTheme,
    )
    private fun inflate(): View = android.view.LayoutInflater.from(themedContext())
        .inflate(R.layout.view_reachability, null)
    private fun View.cfGroup() = findViewById<RadioGroup>(R.id.tunnel_mode_group)
    /** The ids of the radio rows a group holds, in the order it draws them. */
    private fun RadioGroup.ids(): List<Int> = (0 until childCount).map { getChildAt(it).id }
    @Test
    fun `the cloudflare mode group holds exactly its three modes`() {
        assertEquals(
            "the Cloudflare group holds quick, named and auto, in that order, and nothing else",
            listOf(R.id.tunnel_mode_quick, R.id.tunnel_mode_named, R.id.tunnel_mode_auto),
            inflate().cfGroup().ids(),
        )
    }
    /** The themed context has to resolve for the layout assertion to mean anything. */
    @Test
    fun `theme wrapper resolves`() {
        View(themedContext())
    }
}
