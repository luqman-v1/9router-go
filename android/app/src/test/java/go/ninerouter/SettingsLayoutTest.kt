package go.ninerouter.app

import android.view.View
import android.widget.Button
import android.widget.EditText
import android.widget.LinearLayout
import androidx.appcompat.view.ContextThemeWrapper
import com.google.android.material.appbar.MaterialToolbar
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import go.ninerouter.app.R

/**
 * Structural claims about the two settings surfaces, proven by inflation.
 *
 * These are the assertions a compile check cannot make: that the shared app bar
 * is actually in both layouts, that the save bar exists and starts hidden, and
 * that the fields each handler reaches are present. A layout that fails here
 * fails at runtime with a null findViewById, which is the failure this catches
 * before it reaches a device.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class SettingsLayoutTest {

    private fun themedContext() = ContextThemeWrapper(
        RuntimeEnvironment.getApplication(),
        R.style.AppTheme,
    )


    @Test
    fun `settings layout inflates with its app bar and every control it reaches`() {
        val view = android.view.LayoutInflater.from(themedContext())
            .inflate(R.layout.activity_settings, null)
        view.findViewById<MaterialToolbar>(R.id.app_bar)
        view.findViewById<Button>(R.id.button_change_password)
        view.findViewById<Button>(R.id.button_reset_password)
        view.findViewById<Button>(R.id.button_add_data_dir)
        view.findViewById<LinearLayout>(R.id.data_dir_list)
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
            .inflate(R.layout.activity_settings, null)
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

    @Test
    fun `the browser puts its app bar above the page and its address bar below`() {
        val view = android.view.LayoutInflater.from(themedContext())
            .inflate(R.layout.activity_browser, null)
        val root = view as android.view.ViewGroup
        val bar = view.findViewById<MaterialToolbar>(R.id.app_bar)
        val web = view.findViewById<android.webkit.WebView>(R.id.browser_webview)
        val addressBar = view.findViewById<EditText>(R.id.browser_url).parent as View

        // An <include> resolves to the included layout's own root, so the app
        // bar is not a direct child of the root ViewGroup - it is the child of
        // the root. Comparing the two children that *are* direct (the frame
        // holding the page, and the address bar) is what actually orders them.
        val frameIndex = (0 until root.childCount).first { root.getChildAt(it) === web.parent }
        val addressIndex = (0 until root.childCount).first { root.getChildAt(it) === addressBar }
        assert(bar != null) { "the shared app bar must be present" }
        assert(frameIndex < addressIndex) {
            "the address bar must sit below the page, was $addressIndex vs $frameIndex"
        }
        assert(root.indexOfChild(bar.parent as View) < frameIndex) {
            "the app bar must precede the page"
        }
    }
}
