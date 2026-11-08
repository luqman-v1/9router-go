package go.ninerouter.app

import android.os.Build
import android.view.View
import android.widget.Button
import androidx.appcompat.view.ContextThemeWrapper
import go.ninerouter.app.R
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.android.controller.ActivityController
import org.robolectric.annotation.Config

/**
 * The three gateway verbs, proven at the press rather than at the wiring.
 *
 * Each button is clicked on a fragment attached to a real host activity, and
 * the intent the companion helpers were asked to send is read back from the
 * shadow application. A layout-level assertion that the ids exist says
 * nothing about which verb a button sends - the failure this catches is Run
 * sending STOP, which would stop a running gateway from the button that reads
 * "Run" and look exactly like a gateway that will not start.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class HomeVerbsTest {
    private fun themedContext() = ContextThemeWrapper(
        RuntimeEnvironment.getApplication(),
        R.style.AppTheme,
    )

    /** The actions [GatewayService] was asked to perform, in order. */
    private fun startedActions(): List<String> {
        val app = RuntimeEnvironment.getApplication()
        return shadowOf(app).getAllStartedServices().mapNotNull { it.action }
    }

    /**
     * Attaches [HomeFragment] to a host activity the way the app does, so its
     * view exists and its listeners are the ones production installs.
     */
    private fun <T> withHome(body: (View) -> T): T {
        val controller: ActivityController<androidx.fragment.app.FragmentActivity> =
            Robolectric.buildActivity(androidx.fragment.app.FragmentActivity::class.java).setup()
        val fragment = HomeFragment()
        controller.get().supportFragmentManager
            .beginTransaction()
            .add(android.R.id.content, fragment, "home")
            .commitNowAllowingStateLoss()
        val root = fragment.requireView()
        val result = body(root)
        controller.pause().stop().destroy()
        return result
    }

    @Test
    fun `each verb asks the service for its own action`() {
        // The gateway is down for this run, so Run is the verb that starts it;
        // Restart and Stop are what the other two states need, and their
        // enabled state is asserted in the test below.
        val actions = withHome { root ->
            val run = root.findViewById<Button>(R.id.button_run)
            check(run.isEnabled) { "run is disabled at rest" }
            run.performClick()
            startedActions()
        }
        check(actions.takeLast(1) == listOf(GatewayService.ACTION_START)) {
            "run sent $actions"
        }
    }

    /**
     * Restart and Stop follow the status: with the gateway down there is
     * nothing to restart or stop, and a Stop that is always enabled is the
     * button that reports "stopped" and keeps inviting the press. Run stays
     * enabled in both states - it is the one verb that always has something
     * to do.
     */
    @Test
    fun `restart and stop are disabled while the gateway is down`() {
        GatewayService.isRunning.set(false)
        withHome { root ->
            val restart = root.findViewById<Button>(R.id.button_restart)
            val stop = root.findViewById<Button>(R.id.button_stop)
            check(!restart.isEnabled) { "restart is enabled while the gateway is down" }
            check(!stop.isEnabled) { "stop is enabled while the gateway is down" }
            Unit
        }
    }

    /**
     * With the gateway up, Restart and Stop are the two verbs that have
     * something to act on - and each still sends its own action, which is the
     * half the disabled state above cannot prove: a Restart that sent STOP
     * would drop in-flight streams and look like a crash.
     */
    @Test
    fun `restart and stop send their own actions while the gateway is up`() {
        GatewayService.isRunning.set(true)
        val actions = withHome { root ->
            val restart = root.findViewById<Button>(R.id.button_restart)
            val stop = root.findViewById<Button>(R.id.button_stop)
            check(restart.isEnabled) { "restart is disabled while the gateway is up" }
            check(stop.isEnabled) { "stop is disabled while the gateway is up" }
            restart.performClick()
            stop.performClick()
            startedActions()
        }
        check(
            actions.takeLast(2) == listOf(
                GatewayService.ACTION_RESTART,
                GatewayService.ACTION_STOP,
            ),
        ) { "verbs sent $actions" }
    }
}
