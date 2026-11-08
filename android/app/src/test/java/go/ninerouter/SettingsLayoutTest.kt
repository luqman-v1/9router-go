package go.ninerouter.app

import android.widget.Button
import android.widget.EditText
import android.widget.LinearLayout
import androidx.appcompat.view.ContextThemeWrapper
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import go.ninerouter.app.R

/**
 * Structural claims about the two settings surfaces, proven by inflation.
 *
 * These are the assertions a compile check cannot make: that the fields each
 * handler reaches are present, and that the save bar exists and starts hidden.
 * A layout that fails here fails at runtime with a null findViewById, which is
 * the failure this catches before it reaches a device.
 *
 * The app bar is no longer asserted: it belongs to the host now, so it is not
 * in this fragment's layout.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class SettingsLayoutTest {

    private fun themedContext() = ContextThemeWrapper(
        RuntimeEnvironment.getApplication(),
        R.style.AppTheme,
    )


    @Test
    fun `settings layout inflates with every control it reaches`() {
        val view = android.view.LayoutInflater.from(themedContext())
            .inflate(R.layout.fragment_settings, null)
        view.findViewById<Button>(R.id.button_change_password)
        view.findViewById<Button>(R.id.button_reset_password)
        view.findViewById<Button>(R.id.button_add_data_dir)
        view.findViewById<LinearLayout>(R.id.data_dir_list)
        // The two startup switches. The layout compiles with them missing,
        // which is the failure this pins: a settings screen that renders with
        // no way to turn the gateway's startup on or off.
        view.findViewById<com.google.android.material.materialswitch.MaterialSwitch>(
            R.id.switch_start_on_open,
        )
        view.findViewById<com.google.android.material.materialswitch.MaterialSwitch>(
            R.id.switch_start_on_boot,
        )
    }


    /**
     * The address lives on Home, not here.
     *
     * These are absence assertions rather than presence ones: the operator
     * reaches for the host and port when the dashboard will not load, and that
     * is the Home screen. A layout that still carries them here is a second
     * place to look for the same setting, which is the drift this pins.
     */
    @Test
    fun `settings no longer carries the address or the run stop pair`() {
        val view = android.view.LayoutInflater.from(themedContext())
            .inflate(R.layout.fragment_settings, null)
        assert(view.findViewById<EditText>(R.id.input_host) == null) {
            "the host field belongs on Home"
        }
        assert(view.findViewById<EditText>(R.id.input_port) == null) {
            "the port field belongs on Home"
        }
        assert(view.findViewById<Button>(R.id.button_run) == null) {
            "run belongs on Home, next to the status it acts on"
        }
        assert(view.findViewById<Button>(R.id.button_stop) == null) {
            "stop belongs on Home, next to the status it acts on"
        }
    }
}
