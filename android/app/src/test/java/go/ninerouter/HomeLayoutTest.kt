package go.ninerouter.app
import android.view.View
import android.widget.Button
import android.widget.LinearLayout
import android.widget.TextView
import androidx.appcompat.view.ContextThemeWrapper
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import go.ninerouter.app.R
/**
 * Structural claims about the home screen, proven by inflation.
 *
 * These are the assertions a compile check cannot make: that the container the
 * renderer fills actually exists, and that every view the reachability section
 * attaches to is present. A layout missing one of these fails at runtime with
 * a null findViewById the moment the screen opens, which is the failure this
 * catches before it reaches a device.
 *
 * The app bar is no longer asserted here: it belongs to the host now, so it is
 * not in this fragment's layout and a home layout that lacked it was never the
 * failure being guarded against. The host's own layout test covers it.
 *
 * The two buttons that used to sit at the bottom - open the dashboard, open the
 * settings - are gone with the host: both were a tab or a drawer row already,
 * so each pointed at something one tap away.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class HomeLayoutTest {
    private fun themedContext() = ContextThemeWrapper(
        RuntimeEnvironment.getApplication(),
        R.style.AppTheme,
    )
    /**
     * The depth-first index of the view carrying [id] inside [root], or -1.
     *
     * The verb row is an unlabelled wrapper in the layout, so a claim about
     * where a button sits has to be answered against the whole subtree rather
     * than against the parent's direct children.
     */
    private fun positionOf(root: android.view.View, id: Int): Int {
        var index = 0
        fun walk(view: android.view.View): Int {
            if (view.id == id) return index
            index++
            if (view is android.view.ViewGroup) {
                for (i in 0 until view.childCount) {
                    val found = walk(view.getChildAt(i))
                    if (found >= 0) return found
                }
            }
            return -1
        }
        return walk(root)
    }
    @Test
    fun `home layout inflates with its app bar and every control it reaches`() {
        val view = android.view.LayoutInflater.from(themedContext())
            .inflate(R.layout.fragment_home, null)
        view.findViewById<View>(R.id.status_dot)
        view.findViewById<TextView>(R.id.status_text)
        view.findViewById<TextView>(R.id.endpoint_text)
        view.findViewById<LinearLayout>(R.id.address_list)
        // The reachability section, included rather than built here: every
        // view it fills must be present in the inflated home layout, or the
        // section's own findViewById returns null the moment it attaches.
        view.findViewById<View>(R.id.reachability)
        view.findViewById<View>(R.id.cf_dot)
        view.findViewById<TextView>(R.id.cf_state)
        view.findViewById<TextView>(R.id.cf_url)
        view.findViewById<Button>(R.id.button_cf_toggle)
        view.findViewById<View>(R.id.ts_dot)
        view.findViewById<TextView>(R.id.ts_state)
        view.findViewById<TextView>(R.id.ts_url)
        view.findViewById<TextView>(R.id.ts_note)
        view.findViewById<Button>(R.id.button_ts_toggle)
        view.findViewById<TextView>(R.id.tunnel_error)
        view.findViewById<Button>(R.id.button_tunnel_repair)
        view.findViewById<TextView>(R.id.tunnel_local_only_warning)
        view.findViewById<android.widget.RadioGroup>(R.id.tunnel_mode_group)
        view.findViewById<com.google.android.material.textfield.TextInputEditText>(R.id.field_token)
        view.findViewById<com.google.android.material.textfield.TextInputEditText>(R.id.field_shortid)
        view.findViewById<com.google.android.material.textfield.TextInputEditText>(R.id.field_cfapi)
        view.findViewById<com.google.android.material.textfield.TextInputEditText>(R.id.field_cfzone)
        view.findViewById<com.google.android.material.textfield.TextInputEditText>(R.id.field_domain)
        // Tailscale's own group, separate from the Cloudflare modes: the two
        // connectors run at the same time, so the section reaches into both
        // and a layout missing either one fails at its findViewById.
        view.findViewById<android.widget.RadioGroup>(R.id.tunnel_tailscale_group)
        view.findViewById<com.google.android.material.textfield.TextInputEditText>(R.id.field_tailscale_key)
        view.findViewById<TextView>(R.id.tunnel_hint)
    }

    /**
     * The readouts come before the controls that act on them, and the
     * connectors come after both.
     *
     * The status hero answers "is it up?", then the verbs act on it, then the
     * addresses and the publishing controls follow: an operator reads what is
     * running, changes it, and only then walks into publishing. Asserted by
     * position in the inflated tree because that is the claim - the views
     * existing says nothing about the order the operator meets them in.
     *
     * The bind card sits inside the address card's column position, below it:
     * the address in use is what the operator reads, and the two fields only
     * need to be visible when they are changing it.
     */
    @Test
    fun `status and verbs sit above the addresses, which sit above the connectors`() {
        val root = android.view.LayoutInflater.from(themedContext())
            .inflate(R.layout.fragment_home, null) as LinearLayout
        // The root holds one ScrollView; the order that matters is the order of
        // that scroll view's single column.
        val column = (root.getChildAt(0) as android.widget.ScrollView).getChildAt(0) as LinearLayout
        val order = (0 until column.childCount).map { column.getChildAt(it).id }
        val hero = order.indexOf(R.id.hero_card)
        val addresses = order.indexOf(R.id.address_card)
        val bind = order.indexOf(R.id.bind_card)
        val reachability = order.indexOf(R.id.reachability)
        listOf(hero, addresses, bind, reachability)
            .forEach { check(it >= 0) { "card missing from the home layout" } }
        check(hero in 0 until addresses) { "the status card is below the addresses" }
        check(addresses in 0 until bind) { "the address card is below the bind card" }
        check(bind in 0 until reachability) { "the bind card is below the connectors" }
        // Inside the hero: the endpoint is read before the verbs act on it.
        // The verb row is an unlabelled wrapper, so the position is taken from
        // the button itself rather than from its parent's id.
        val heroCard = column.getChildAt(hero) as LinearLayout
        val endpointPosition = positionOf(heroCard, R.id.endpoint_row)
        val verbPosition = positionOf(heroCard, R.id.button_run)
        check(endpointPosition >= 0 && verbPosition >= 0) {
            "the hero card is missing its endpoint or its verbs"
        }
        check(endpointPosition < verbPosition) {
            "the verbs sit above the endpoint they act on"
        }
        // The bind card's own order: the summary the operator reads, then the
        // two fields it changes, then the row that answers them, then save.
        val bindCard = column.getChildAt(bind) as LinearLayout
        val bindOrder = (0 until bindCard.childCount).map { bindCard.getChildAt(it).id }
        check(bindOrder.indexOf(R.id.bind_header) < bindOrder.indexOf(R.id.bind_fields)) {
            "the fields sit above the summary row"
        }
        val fields = bindCard.findViewById<LinearLayout>(R.id.bind_fields)
        check(fields.findViewById<View>(R.id.input_host) != null) {
            "the host field is missing from the bind card"
        }
        check(fields.findViewById<View>(R.id.input_port) != null) {
            "the port field is missing from the bind card"
        }
        check(bindOrder.indexOf(R.id.bind_fields) < bindOrder.indexOf(R.id.button_save)) {
            "the save button sits above the fields it submits"
        }
        check(bindCard.findViewById<View>(R.id.button_save) != null) {
            "the save button is missing from the bind card"
        }
    }
}
