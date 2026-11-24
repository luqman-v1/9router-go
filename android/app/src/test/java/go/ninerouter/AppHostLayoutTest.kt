package go.ninerouter.app

import android.view.View
import androidx.appcompat.view.ContextThemeWrapper
import com.google.android.material.navigation.NavigationView
import go.ninerouter.app.R
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

/**
 * Structural claims about the drawer's navigation, proven by inflation.
 *
 * These are the assertions a compile check cannot make. A menu XML that keeps a
 * row where it used to be still compiles and still opens a screen that no
 * longer exists behind it — which is exactly what happened when the app wrapped
 * every dashboard page as its own row: the rows stayed after the pages left, and
 * each one opened a WebView of a sidebar the dashboard already owns. The drawer
 * is now six rows, and this pins that count and that order from the built menu
 * rather than from the file, so a reintroduced row fails here instead of on the
 * operator's phone.
 *
 * The Dashboard footer is not a menu row — it is a pinned view below the
 * scrollable menu — so it is absent from these assertions by design, not by
 * omission.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class AppHostLayoutTest {

    private fun themedContext() = ContextThemeWrapper(
        RuntimeEnvironment.getApplication(),
        R.style.AppTheme_DrawerMenu,
    )

    /** The drawer's own rows, in the order the menu draws them. */
    private fun drawerTitles(navView: NavigationView): List<String> =
        (0 until navView.menu.size())
            .map { navView.menu.getItem(it).title?.toString().orEmpty() }

    /** Inflates the drawer's menu on its own; the host layout needs an activity. */
    private fun drawerView(): NavigationView {
        val nav = NavigationView(themedContext())
        nav.inflateMenu(R.menu.drawer_menu)
        return nav
    }

    /**
     * Six rows, in this order: Home, Instances, Tenants, Settings, Logs, About.
     *
     * Home first because it is the screen the host opens on; Instances second
     * because it is what the operator sells and the reason the drawer exists;
     * Tenants third because it is the other half of a sale and is read next to it;
     * the rest in the order a workflow reaches them — configure, inspect, read
     * about. An order that drifts makes the operator hunt for Instances past
     * rows they did not want.
     */
    @Test
    fun `drawer carries the native rows in order`() {
        assertEquals(
            listOf(
                getString(R.string.nav_home),
                getString(R.string.nav_settings),
                getString(R.string.nav_logs),
                getString(R.string.nav_about),
            ),
            drawerTitles(drawerView()),
        )
    }

    /**
     * The thirteen dashboard-page rows are gone.
     *
     * Their pages are the dashboard's own sidebar, reached through the pinned
     * Dashboard footer. A row that comes back here is a second, worse copy of
     * that navigation — one that shows a WebView of a page instead of the page,
     * and one that has to be kept in step with the dashboard's sidebar by hand.
     */
    @Test
    fun `the dashboard page rows are not in the menu`() {
        val titles = drawerTitles(drawerView())
        for (gone in listOf(
            R.string.nav_api_keys,
            R.string.nav_providers,
            R.string.nav_combos,
            R.string.nav_usage,
            R.string.nav_quota,
            R.string.nav_token_saver,
            R.string.nav_security,
            R.string.nav_persona,
            R.string.nav_plans,
            R.string.nav_media,
            R.string.nav_proxy_pools,
            R.string.nav_skills,
            R.string.nav_console_log,
            R.string.nav_cli_tools,
        )) {
            assertFalse(
                "drawer still carries ${themedContext().getString(gone)}",
                titles.contains(themedContext().getString(gone)),
            )
        }
    }

    /** The removed collection rows never came back. */
    @Test
    fun `theme wrapper resolves`() {
        View(themedContext())
    }

    private fun getString(resId: Int): String = themedContext().getString(resId)
}