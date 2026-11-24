package go.ninerouter.app
import android.content.Intent
import androidx.appcompat.view.ContextThemeWrapper
import go.ninerouter.app.R
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.android.controller.ActivityController
import org.robolectric.annotation.Config
import android.os.Looper
/**
 * The two startup triggers, proven at the press and at the broadcast.
 *
 * These are behaviour assertions rather than structural ones. A layout check
 * says the switches exist; this says what they do - that the host starts the
 * gateway when it opens, that turning the setting off leaves it alone, and
 * that the boot broadcast is what wakes the gateway after a reboot. Each of
 * those is a line of wiring that compiles silently when it is missing: the
 * host that never calls start() looks exactly like one that does, until an
 * operator opens the app and finds a dashboard that cannot connect.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class StartupTest {
    private fun themedContext() = ContextThemeWrapper(
        RuntimeEnvironment.getApplication(),
        R.style.AppTheme,
    )
    /** The actions [GatewayService] was asked to perform, in order. */
    private fun startedActions(): List<String> =
        shadowOf(RuntimeEnvironment.getApplication()).getAllStartedServices().mapNotNull { it.action }

    /**
     * Sends a broadcast and lets the main looper run it.
     *
     * Robolectric delivers broadcasts to the main looper, so without the idle
     * the receiver has not run by the time the assertion reads the shadow -
     * the test would fail on a receiver that works on a device.
     */
    private fun sendBroadcast(action: String) {
        RuntimeEnvironment.getApplication().sendBroadcast(Intent(action))
        shadowOf(Looper.getMainLooper()).idle()
    }

    /** A fresh config, so a write in one test cannot leak into the next. */
    private fun config(): GatewayConfig = GatewayConfig(themedContext())

    /**
     * The defaults, which are the decision this test exists for.
     *
     * App-open defaults on: the gateway is what every screen serves, and a
     * cold open that leaves it down shows dashes until the operator finds
     * Run. Boot defaults off: a foreground service appearing after a reboot
     * on an operator who never asked for it is the worse surprise, and
     * Android only delivers the boot broadcast to an app that has been
     * opened once, so an on-by-default boot switch would read as broken on
     * the first boot after install.
     */
    @Test
    fun `app open defaults on and boot defaults off`() {
        val config = config()
        assert(config.startOnAppOpen) { "opening the app should start the gateway by default" }
        assert(!config.startOnBoot) { "booting the device should not start the gateway by default" }
    }

    /**
     * Each toggle round-trips through SharedPreferences, so a switch that
     * renders on but writes nowhere is caught here rather than by an operator
     * who reboots and finds the gateway gone.
     */
    @Test
    fun `both toggles persist`() {
        val config = config()
        config.startOnAppOpen = false
        config.startOnBoot = true
        assert(!GatewayConfig(themedContext()).startOnAppOpen) { "app-open toggle did not persist" }
        assert(GatewayConfig(themedContext()).startOnBoot) { "boot toggle did not persist" }
    }

    /**
     * The host starts the gateway on a cold open.
     *
     * The action is read from the shadow application, the same way
     * [HomeVerbsTest] reads the Run button's: the failure this catches is a
     * host whose onCreate skips the start, which is invisible until the
     * dashboard tab cannot connect.
     */
    @Test
    fun `opening the host starts the gateway`() {
        val config = config()
        config.startOnAppOpen = true
        val controller: ActivityController<AppHostActivity> =
            Robolectric.buildActivity(AppHostActivity::class.java).setup()
        assert(GatewayService.ACTION_START in startedActions()) {
            "the host did not start the gateway on open: ${startedActions()}"
        }
        controller.pause().stop().destroy()
    }

    /**
     * The off switch is honoured: an operator who turned it off gets an app
     * that does not start anything.
     *
     * This is the assertion that makes the default safe to ship - the
     * behaviour the app had before the setting existed is still reachable.
     */
    @Test
    fun `opening the host starts nothing when the setting is off`() {
        val config = config()
        config.startOnAppOpen = false
        val controller: ActivityController<AppHostActivity> =
            Robolectric.buildActivity(AppHostActivity::class.java).setup()
        assert(startedActions().isEmpty()) {
            "the host started the gateway with the setting off: ${startedActions()}"
        }
        controller.pause().stop().destroy()
    }

    /**
     * The boot broadcast starts the gateway, and only when the setting is on.
     *
     * A rotation is not a boot, so the second case sends the broadcast with
     * the setting off and asserts nothing was started. The receiver reads the
     * setting at broadcast time rather than caching it, which is what makes
     * this pair meaningful: a cached value would pass the first and fail the
     * second.
     */
    @Test
    fun `boot broadcast starts the gateway only when the setting is on`() {
        val config = config()
        config.startOnBoot = true
        sendBroadcast(Intent.ACTION_BOOT_COMPLETED)
        assert(GatewayService.ACTION_START in startedActions()) {
            "boot broadcast did not start the gateway: ${startedActions()}"
        }
    }

    @Test
    fun `boot broadcast starts nothing when the setting is off`() {
        val config = config()
        config.startOnBoot = false
        sendBroadcast(Intent.ACTION_BOOT_COMPLETED)
        assert(startedActions().isEmpty()) {
            "boot broadcast started the gateway with the setting off: ${startedActions()}"
        }
    }

    /**
     * The receiver ignores every other action it is handed.
     *
     * LOCKED_BOOT_COMPLETED arrives on some devices before the user is
     * unlocked, and starting a foreground service from that context is
     * refused; the receiver's contract is that it answers one action only.
     */
    @Test
    fun `other actions are ignored`() {
        val config = config()
        config.startOnBoot = true
        sendBroadcast(Intent.ACTION_LOCKED_BOOT_COMPLETED)
        assert(startedActions().isEmpty()) {
            "the receiver answered an action it should ignore: ${startedActions()}"
        }
    }

    /**
     * The Settings screen opens with both switches readable.
     *
     * This is the regression test for the crash that shipped the setting:
     * `SettingsFragment` declares its inflated layout as a `lateinit root`
     * field and every helper reaches through it, but onCreateView never
     * assigned it - the first helper to run, reflectBindHost(), threw
     * UninitializedPropertyAccessException and the screen died on open. The
     * switches were invisible on a device because the screen carrying them
     * could not be opened at all.
     *
     * Inflating the fragment here is what catches it: the exception surfaces
     * as a test failure rather than as a Settings screen an operator cannot
     * reach. The switch states are read back as the observable outcome.
     */
    @Test
    fun `settings opens and shows both startup switches`() {
        val config = config()
        config.startOnAppOpen = true
        config.startOnBoot = false
        val controller: ActivityController<androidx.fragment.app.FragmentActivity> =
            Robolectric.buildActivity(androidx.fragment.app.FragmentActivity::class.java).setup()
        val fragment = SettingsFragment()
        controller.get().supportFragmentManager
            .beginTransaction()
            .add(android.R.id.content, fragment, "settings")
            .commitNowAllowingStateLoss()
        val root = fragment.requireView()
        val openSwitch = root.findViewById<com.google.android.material.materialswitch.MaterialSwitch>(
            R.id.switch_start_on_open,
        )
        val bootSwitch = root.findViewById<com.google.android.material.materialswitch.MaterialSwitch>(
            R.id.switch_start_on_boot,
        )
        assert(openSwitch != null && bootSwitch != null) {
            "the startup switches are missing from the settings layout"
        }
        assert(openSwitch.isChecked) { "the app-open switch should reflect the stored on" }
        assert(!bootSwitch.isChecked) { "the boot switch should reflect the stored off" }
        // The press writes the setting, which is the other half of the
        // contract: a switch that renders the stored value but never persists
        // a change is a control that looks alive.
        bootSwitch.isChecked = true
        assert(GatewayConfig(themedContext()).startOnBoot) { "the boot switch did not persist" }
        controller.pause().stop().destroy()
    }
}
