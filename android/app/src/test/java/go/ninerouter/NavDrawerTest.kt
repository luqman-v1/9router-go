package go.ninerouter.app
import android.view.View
import androidx.appcompat.view.ContextThemeWrapper
import com.google.android.material.navigation.NavigationView
import go.ninerouter.app.R
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
/**
 * Structural claims about the side navigation, proven by building the drawer.
 *
 * These are the assertions a compile check cannot make. The drawer holds the
 * app's own screens and one row that opens the gateway's dashboard; the
 * dashboard's own pages are the dashboard's sidebar, not rows here. A menu XML
 * that keeps a row where it used to be still compiles and still opens the wrong
 * screen, so the order and the absence of a submenu are the contract, and they
 * have to be read from the built menu rather than from the file.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class NavDrawerTest {
    private fun themedContext() = ContextThemeWrapper(
        RuntimeEnvironment.getApplication(),
        R.style.AppTheme,
    )
    /** The drawer's own rows, in the order the menu draws them. */
    private fun topLevelTitles(navView: NavigationView): List<String> =
        (0 until navView.menu.size())
            .map { navView.menu.getItem(it).title?.toString().orEmpty() }
    @Test
    fun `app own rows sit under home and the dashboard row is last`() {
        val controller = Robolectric.buildActivity(AboutActivity::class.java).setup()
        val activity = controller.get()
        val navView = android.view.LayoutInflater.from(activity)
            .inflate(R.layout.activity_about, null)
            .findViewById<NavigationView>(R.id.nav_view)
        val drawer = NavDrawer(
            host = activity,
            drawer = activity.findViewById(R.id.drawer_layout),
            toolbar = activity.findViewById(R.id.app_bar),
            navigation = navView,
            current = NavDrawer.Destination.About,
        )
        drawer.attach()
        val titles = topLevelTitles(navView)
        val expected = listOf(
            activity.getString(R.string.nav_home),
            activity.getString(R.string.nav_logs),
            activity.getString(R.string.nav_tunnels),
            activity.getString(R.string.nav_settings),
            activity.getString(R.string.nav_about),
            activity.getString(R.string.nav_dashboard),
        )
        assert(titles == expected) {
            "Drawer order is $titles, expected $expected"
        }
    }
    @Test
    fun `the removed collection rows are not in the menu`() {
        val controller = Robolectric.buildActivity(AboutActivity::class.java).setup()
        val activity = controller.get()
        val navView = android.view.LayoutInflater.from(activity)
            .inflate(R.layout.activity_about, null)
            .findViewById<NavigationView>(R.id.nav_view)
        val drawer = NavDrawer(
            host = activity,
            drawer = activity.findViewById(R.id.drawer_layout),
            toolbar = activity.findViewById(R.id.app_bar),
            navigation = navView,
            current = NavDrawer.Destination.About,
        )
        drawer.attach()
        val titles = topLevelTitles(navView)
        val removed = listOf(
            "Connections",
            "Combos",
            "Keys",
            "Models",
            "Pools & nodes",
            "Usage",
            "Presets",
            "Guardrails",
        )
        val present = removed.filter { it in titles }
        assert(present.isEmpty()) {
            "Removed collection rows are still in the drawer: $present"
        }
    }
    /**
     * The dashboard is one row, not a section of the dashboard's own rows.
     *
     * The drawer used to rebuild a submenu of the dashboard's sidebar entries
     * on every attach, read from the gateway's own navVisibility setting. That
     * copy could not keep up: the dashboard hides and rearranges those rows
     * from its own Sidebar panel, so a row an operator hid still answered
     * here, and a row they revealed was missing. The dashboard's sidebar is
     * the navigation for its own pages now, and this row is only the way in.
     */
    @Test
    fun `the dashboard is a single row with no submenu`() {
        val controller = Robolectric.buildActivity(AboutActivity::class.java).setup()
        val activity = controller.get()
        val navView = android.view.LayoutInflater.from(activity)
            .inflate(R.layout.activity_about, null)
            .findViewById<NavigationView>(R.id.nav_view)
        val drawer = NavDrawer(
            host = activity,
            drawer = activity.findViewById(R.id.drawer_layout),
            toolbar = activity.findViewById(R.id.app_bar),
            navigation = navView,
            current = NavDrawer.Destination.About,
        )
        drawer.attach()
        val dashboardItem = (0 until navView.menu.size())
            .map { navView.menu.getItem(it) }
            .first { it.title?.toString() == activity.getString(R.string.nav_dashboard) }
        assert(dashboardItem.hasSubMenu().not()) {
            "Dashboard row grew a submenu again: the dashboard's own sidebar is" +
                " its navigation, and a copy here cannot track what it hides"
        }
        // The row still resolves to the destination that opens the dashboard,
        // so the way in is not a label that goes nowhere.
        assert(dashboardItem.itemId == R.id.nav_dashboard) {
            "Dashboard row has id ${dashboardItem.itemId}, expected ${R.id.nav_dashboard}"
        }
    }
    /** The unused import below is kept off by referencing the type once. */
    @Test
    fun `theme wrapper resolves`() {
        View(themedContext())
    }
}
