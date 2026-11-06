package go.ninerouter.app

import android.content.Intent
import android.view.View
import android.widget.TextView
import androidx.appcompat.app.AppCompatActivity
import com.google.android.material.navigation.NavigationView

/**
 * The side navigation shared by the app's four screens.
 *
 * Why a helper and not a base activity: the four screens already extend
 * [AppCompatActivity] and three of them own a distinct lifecycle (the
 * dashboard's WebView, the log reader's thread, the launcher's status
 * poller). A base class would have to know about all of that, and the first
 * screen that needed something the base did not offer would fork the
 * hierarchy again. Attaching a drawer to an existing activity is three lines
 * and keeps each screen's lifecycle its own.
 *
 * The drawer's state is deliberately global rather than per-screen:
 * [GatewayService.isRunning] is the same flag every screen reads, and a
 * header that reports a different gateway per screen would be a lie. It is
 * refreshed on every resume because the operator can stop the gateway from
 * the notification or from another screen, and the drawer is the one surface
 * that is visible across all of them.
 *
 * @param host the activity that owns the drawer
 * @param drawer the [androidx.drawerlayout.widget.DrawerLayout] in the host's layout
 * @param toolbar the host's app bar, whose navigation icon toggles the drawer;
 *   null when the host has no app bar, which is the dashboard screen - the
 *   dashboard's own top bar is the bar there, and drawing a native one over it
 *   covered the hamburger that opens the dashboard's own sidebar
 * @param navigation the [NavigationView] holding the menu
 * @param current the destination this screen represents, so it can be marked
 *   as selected instead of letting the operator tap back into it
 */
class NavDrawer(
    private val host: AppCompatActivity,
    private val drawer: androidx.drawerlayout.widget.DrawerLayout,
    private val toolbar: com.google.android.material.appbar.MaterialToolbar?,
    private val navigation: NavigationView,
    private val current: Destination,
) {
    /**
     * Where a drawer item goes.
     *
     * A sealed class rather than an enum so a future destination that carries
     * data has a place to put it; the six today are all plain screens.
     */
    sealed class Destination {
        /** The launcher's own screen: environment, status, run/stop. */
        data object Home : Destination()

        /** The dashboard's own default page, in the WebView. */
        data object Dashboard : Destination()

        data object Settings : Destination()
        data object Logs : Destination()
        data object Tunnels : Destination()
        /** About, which carries the published wiki as a row of its own. */
        data object About : Destination()
    }

    /**
     * The string each destination shows in the drawer header.
     *
     * Kept beside the enum rather than looked up from the menu item, because
     * the menu title and the header title are the same words only by choice:
     * a destination whose menu label had to be shortened for the row would
     * otherwise silently shorten the header too.
     */
    private val Destination.titleRes: Int
        get() = when (this) {
            Destination.Home -> R.string.nav_home
            Destination.Dashboard -> R.string.nav_dashboard
            Destination.Settings -> R.string.nav_settings
            Destination.Logs -> R.string.nav_logs
            Destination.Tunnels -> R.string.nav_tunnels
            Destination.About -> R.string.nav_about
        }

    private val statusDot: View = navigation.getHeaderView(0).findViewById(R.id.status_dot)
    private val statusText: TextView = navigation.getHeaderView(0).findViewById(R.id.status_text)
    private val statusEndpoint: TextView =
        navigation.getHeaderView(0).findViewById(R.id.status_endpoint)
    private val brandVersion: TextView =
        navigation.getHeaderView(0).findViewById(R.id.brand_version)

    /**
     * Wires the drawer to its host.
     *
     * Idempotent: [attach] is called from each activity's `onCreate`, which
     * runs again after a configuration change, and a second
     * `setNavigationOnClickListener` on the same toolbar would stack two
     * listeners - the first added runs first, so the drawer would open twice
     * per tap on the second rotation.
     */
    fun attach() {
        // A null toolbar means the host has no app bar of its own: the
        // dashboard screen. Its navigation is the dashboard's own hamburger,
        // and a native icon drawn over that position stole the tap that should
        // have opened the dashboard's sidebar. Everything below the bar still
        // applies - the menu, the header, the row listener - so only the
        // toolbar block is skipped.
        toolbar?.let { bar ->
            bar.setNavigationOnClickListener { drawer.open() }
            // The shared app bar leaves navigationIcon null, because the back
            // arrow is opt-in per screen and a screen that shows one it cannot
            // honour is worse than one that shows none. This is the screen that
            // does honour it, so the icon is set here rather than in the layout
            // - and set with a vector the tint applies to, not a bitmap that
            // would ignore it.
            bar.setNavigationIcon(R.drawable.ic_nav_menu)
            bar.navigationIcon?.setTint(
                androidx.core.content.ContextCompat.getColor(host, R.color.brand_terracotta),
            )
            // The app bar names the screen, set here rather than in each
            // activity. Four activities set their own title string before this
            // line existed, and one of them (Settings) set none at all - which
            // is why the page carried a large heading of its own. One call from
            // the shared helper is the only place the words live, so a screen
            // cannot open unnamed and cannot disagree with the drawer row that
            // points at it.
            bar.title = host.getString(current.titleRes)
        }
        navigation.setCheckedItem(current.menuId)
        navigation.setNavigationItemSelectedListener { item ->
            val destination = destinationFor(item.itemId)
            // Tapping the screen you are already on closes the drawer and does
            // nothing else. Starting it again would put a second copy of the
            // same activity on the stack, and the back gesture would then walk
            // through screens the operator never opened.
            if (destination != null && destination != current) {
                goTo(destination)
            }
            drawer.close()
            true
        }
        refreshStatus()
    }

    /**
     * Repaints the header from the live gateway flag, then corrects it against
     * the gateway itself.
     *
     * The flag alone is not the answer. It lives in this process, so a gateway
     * started by a previous install of the app - or by a restart that outlived
     * the service that launched it - is still serving while the flag says
     * stopped, and the drawer then reports a dead gateway next to a dashboard
     * that loads. The flag is drawn first because it costs nothing, and the
     * probe runs after on a background thread with a short budget: one
     * connection attempt to the public health endpoint, which is what tells
     * the difference between "not up yet" and "not ours".
     */
    fun refreshStatus() {
        val alive = GatewayService.isRunning.get()
        statusText.setText(if (alive) R.string.gateway_running else R.string.gateway_stopped)
        statusDot.setBackgroundResource(
            if (alive) R.drawable.status_dot_running else R.drawable.status_dot_stopped,
        )
        val config = GatewayConfig(host)
        statusEndpoint.text = host.getString(
            R.string.nav_endpoint,
            config.host,
            config.portOrDefault(),
        )
        // The build the operator is looking at, read once per refresh rather
        // than once per activity: the drawer is rebuilt on every attach, and a
        // value that never changed would be a string resource wearing a
        // TextView's clothes. `BuildConfig.GATEWAY_VERSION` carries the `-exp`
        // marker the update channel filters on, so quoting it here means a
        // report can be matched to a binary without asking which one.
        brandVersion.text = host.getString(
            R.string.nav_brand_version,
            BuildConfig.VERSION_NAME,
            BuildConfig.GATEWAY_VERSION,
        )
        probeAlive(alive)
    }
    /**
     * Asks the gateway whether it is up, and repaints the status when the flag
     * and the gateway disagree.
     *
     * The disagreement only ever goes one way in practice: a gateway the flag
     * does not know about. So the probe is skipped when the flag already says
     * running - there is nothing to correct - and it runs on a daemon thread
     * because a 500 ms connect timeout on a cold port is 500 ms the operator
     * would otherwise spend waiting for the drawer to finish drawing. The
     * endpoint is `/health` rather than `/api/version`: it is the one route
     * that answers before the router is ready to serve anything else, which is
     * the same reason MainActivity polls it.
     */
    private fun probeAlive(flagAlive: Boolean) {
        if (flagAlive) return
        Thread {
            val up = try {
                val config = GatewayConfig(host)
                val url = java.net.URL(
                    "http://${config.host}:${config.portOrDefault()}/health",
                )
                (url.openConnection() as java.net.HttpURLConnection).run {
                    connectTimeout = 500
                    readTimeout = 500
                    requestMethod = "GET"
                    responseCode == 200
                }
            } catch (_: Exception) {
                false
            }
            if (up != flagAlive) {
                host.runOnUiThread {
                    statusText.setText(
                        if (up) R.string.gateway_running else R.string.gateway_stopped,
                    )
                    statusDot.setBackgroundResource(
                        if (up) R.drawable.status_dot_running else R.drawable.status_dot_stopped,
                    )
                }
            }
        }.apply {
            name = "nav-status-probe"
            isDaemon = true
            start()
        }
    }

    /**
     * Starts the activity a destination names.
     *
     * A destination is always started fresh rather than brought to the front:
     * these are four distinct surfaces, not four views of one, and a
     * `singleTop` launch mode would make tapping "Settings" from Settings
     silently do nothing while the operator waits for a change.
     */
    private fun goTo(destination: Destination) {
        when (destination) {
            Destination.Home -> start(LauncherActivity::class.java)
            Destination.Dashboard -> start(MainActivity::class.java)
            Destination.Settings -> start(SettingsActivity::class.java)
            Destination.Logs -> start(LogActivity::class.java)
            Destination.Tunnels -> start(TunnelsActivity::class.java)
            Destination.About -> start(AboutActivity::class.java)
        }
    }

    private fun start(target: Class<*>, extras: (android.content.Intent).() -> Unit = {}) {
        val intent = Intent(host, target).apply(extras)
        host.startActivity(intent)
    }

    private val Destination.menuId: Int
        get() = when (this) {
            Destination.Home -> R.id.nav_home
            Destination.Dashboard -> R.id.nav_dashboard
            Destination.Settings -> R.id.nav_settings
            Destination.Logs -> R.id.nav_logs
            Destination.Tunnels -> R.id.nav_tunnels
            Destination.About -> R.id.nav_about
        }
    /**
     * Maps a menu item id to its destination.
     *
     * Explicit rather than positional: `MenuItem.getOrder` is the item's
     * position in the menu, and the two agree only for as long as nobody
     * reorders it. A mapping that silently follows a reorder is the kind of bug
     * that surfaces as "Tunnels opened About" with nothing in the code to
     * explain it.
     */
    private fun destinationFor(itemId: Int): Destination? = when (itemId) {
        R.id.nav_home -> Destination.Home
        R.id.nav_dashboard -> Destination.Dashboard
        R.id.nav_settings -> Destination.Settings
        R.id.nav_logs -> Destination.Logs
        R.id.nav_tunnels -> Destination.Tunnels
        R.id.nav_about -> Destination.About
        // Nothing else is in the menu: the drawer holds the app's own rows and
        // the one dashboard row, all six addressed above. An id that resolves
        // to nothing is not a destination, and `null` is how the caller is told.
        else -> null
    }
}
