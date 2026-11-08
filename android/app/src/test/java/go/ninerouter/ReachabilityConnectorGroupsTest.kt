package go.ninerouter.app
import android.view.View
import android.widget.RadioButton
import android.widget.RadioGroup
import androidx.appcompat.view.ContextThemeWrapper
import com.google.android.material.textfield.TextInputLayout
import go.ninerouter.app.R
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
/**
 * The two connectors' radio groups are independent.
 *
 * Tailscale used to be a fourth row inside the Cloudflare mode group, which
 * made it a shape of Cloudflare request. Two states followed from that, and
 * neither is something the gateway supports:
 *
 *  - Selecting "Named tunnel" hid the Tailscale auth key, so a headless
 *    gateway lost the credential it cannot start without.
 *  - Selecting the Tailscale row and pressing the Cloudflare button called
 *    `POST /api/tunnel/enable` - cloudflared - for an operator who asked for
 *    Funnel.
 *
 * The gateway runs both connectors at once and neither's stop route touches
 * the other, so the two groups have to configure at the same time.
 *
 * Two kinds of assertion, because there are two things to prove. The layout
 * assertions are structural: they read the built XML's row ids, so a row that
 * moves back into the wrong group fails here. The decision assertions call
 * [ReachabilitySection.tailscaleKeyVisible] directly, which is where the
 * visibility rule lives - the listener is only the wiring that applies it, and
 * asserting the wiring would mean an Activity, a coroutine scope, and a
 * gateway call behind it.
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
    private fun View.tsGroup() = findViewById<RadioGroup>(R.id.tunnel_tailscale_group)
    /** The ids of the radio rows a group holds, in the order it draws them. */
    private fun RadioGroup.ids(): List<Int> = (0 until childCount).map { getChildAt(it).id }
    // ---------------------------------------------------------------- layout
    @Test
    fun `tailscale is not a row in the cloudflare mode group`() {
        assertEquals(
            "the Cloudflare group holds exactly its three modes, and Tailscale is not one",
            listOf(R.id.tunnel_mode_quick, R.id.tunnel_mode_named, R.id.tunnel_mode_auto),
            inflate().cfGroup().ids(),
        )
    }
    @Test
    fun `tailscale has its own group with the two login paths`() {
        assertEquals(
            "the Tailscale group holds only its two login methods, not a tunnel shape",
            listOf(R.id.tunnel_ts_login_link, R.id.tunnel_ts_login_key),
            inflate().tsGroup().ids(),
        )
    }
    /**
     * The rows' labels come from the connector strings, not from a shared one,
     * because the two connectors are two things. A row that reads as a
     * Cloudflare mode while it starts Funnel is the bug this layout split
     * fixes, so the label is part of the contract.
     */
    @Test
    fun `the tailscale rows read as tailscale rows`() {
        val view = inflate()
        val linkText = view.findViewById<RadioButton>(R.id.tunnel_ts_login_link).text.toString()
        val keyText = view.findViewById<RadioButton>(R.id.tunnel_ts_login_key).text.toString()
        assertTrue("the login-link row names the login link, got: $linkText", linkText.contains("Login link"))
        assertTrue("the auth-key row names the auth key, got: $keyText", keyText.contains("Auth key"))
    }
    // -------------------------------------------------------------- decision
    /**
     * The rule that the old single group broke: the auth key belongs to the
     * Tailscale group and to nothing else, so no Cloudflare mode can reach it.
     * Picking "auth key" shows the field; picking the login link does not; a
     * group with no selection draws nothing rather than guessing.
     */
    @Test
    fun `only the auth key row shows the tailscale key field`() {
        assertTrue(ReachabilitySection.tailscaleKeyVisible(R.id.tunnel_ts_login_key)!!)
        assertFalse(ReachabilitySection.tailscaleKeyVisible(R.id.tunnel_ts_login_link)!!)
    }
    @Test
    fun `no cloudflare mode has a say in the tailscale key field`() {
        // null, not false: a Cloudflare mode does not hide Tailscale's field
        // either. It simply has no say in it - that is the whole point of the
        // split. Answering false here would read as "a Cloudflare mode hides
        // the key", which is the old bug described in the opposite direction.
        assertNull(ReachabilitySection.tailscaleKeyVisible(R.id.tunnel_mode_quick))
        assertNull(ReachabilitySection.tailscaleKeyVisible(R.id.tunnel_mode_named))
        assertNull(ReachabilitySection.tailscaleKeyVisible(R.id.tunnel_mode_auto))
    }
    @Test
    fun `an unselected group has no answer yet`() {
        // -1 is RadioGroup's "nothing checked", which is the state between
        // inflation and attach() because the layout pins no default.
        assertNull(ReachabilitySection.tailscaleKeyVisible(-1))
    }
    /** The themed context has to resolve for the layout assertions to mean anything. */
    @Test
    fun `theme wrapper resolves`() {
        View(themedContext())
    }
}
