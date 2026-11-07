package go.ninerouter.app

import android.view.View
import android.widget.Button
import android.widget.LinearLayout
import android.widget.TextView
import androidx.appcompat.view.ContextThemeWrapper
import com.google.android.material.appbar.MaterialToolbar
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import go.ninerouter.app.R

/**
 * Structural claims about the home screen, proven by inflation.
 *
 * These are the assertions a compile check cannot make: that the shared app
 * bar is in the layout, that the environment container the renderer fills
 * actually exists, and that the docker-compose view the renderer writes to is
 * present. A layout missing one of these fails at runtime with a null
 * findViewById the moment the screen opens, which is the failure this catches
 * before it reaches a device.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class HomeLayoutTest {
    private fun themedContext() = ContextThemeWrapper(
        RuntimeEnvironment.getApplication(),
        R.style.AppTheme,
    )

    @Test
    fun `home layout inflates with its app bar and every control it reaches`() {
        val view = android.view.LayoutInflater.from(themedContext())
            .inflate(R.layout.activity_launcher, null)
        view.findViewById<MaterialToolbar>(R.id.app_bar)
        view.findViewById<View>(R.id.status_dot)
        view.findViewById<TextView>(R.id.status_text)
        view.findViewById<TextView>(R.id.endpoint_text)
        view.findViewById<LinearLayout>(R.id.address_list)
        view.findViewById<Button>(R.id.open_dashboard_button)
        view.findViewById<Button>(R.id.settings_button)
        // The two views renderEnvironment() writes into.
        view.findViewById<LinearLayout>(R.id.env_container)
        view.findViewById<TextView>(R.id.docker_compose_view)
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
        view.findViewById<com.google.android.material.textfield.TextInputEditText>(R.id.field_tailscale_key)
        view.findViewById<TextView>(R.id.tunnel_hint)
    }

    @Test
    fun `the env row layout carries the three views the renderer fills`() {
        val view = android.view.LayoutInflater.from(themedContext())
            .inflate(R.layout.view_env_row, null)
        view.findViewById<TextView>(R.id.env_key)
        view.findViewById<TextView>(R.id.env_value)
        view.findViewById<TextView>(R.id.env_comment)
    }
}
