package go.ninerouter.app
import android.view.View
import androidx.appcompat.view.ContextThemeWrapper
import com.google.android.material.bottomnavigation.BottomNavigationView
import com.google.android.material.navigation.NavigationView
import go.ninerouter.app.R
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
/**
 * Structural claims about the host's navigation, proven by inflation.
 *
 * These are the assertions a compile check cannot make. The host replaced the
 * side navigation that held every screen, and the two surfaces that move with
 * it are the ones this pins: the bottom bar carries exactly two tabs, and the
 * drawer inside the app tab carries the four native screens and no dashboard
 * row - the dashboard is a tab now, so a drawer row that still opens it is a
 * second way to reach the same place, and a menu XML that keeps one compiles
 * and still answers the wrong gesture.
 *
 * A menu XML that keeps a row where it used to be still compiles and still
 * opens the wrong screen, so the order and the absence are the contract, and
 * they have to be read from the built menu rather than from the file.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class AppHostLayoutTest {
    private fun themedContext() = ContextThemeWrapper(
        RuntimeEnvironment.getApplication(),
        R.style.AppTheme,
    )
    /** The bottom bar's tabs, in the order the menu draws them. */
    private fun bottomTitles(bottomNav: BottomNavigationView): List<String> =
        (0 until bottomNav.menu.size())
            .map { bottomNav.menu.getItem(it).title?.toString().orEmpty() }
    /** The drawer's own rows, in the order the menu draws them. */
    private fun drawerTitles(navView: NavigationView): List<String> =
        (0 until navView.menu.size())
            .map { navView.menu.getItem(it).title?.toString().orEmpty() }
    /** Inflates the host's own layout, which holds both navigation surfaces. */
    private fun hostViews(): Pair<BottomNavigationView, NavigationView> {
        val root = android.view.LayoutInflater.from(themedContext())
            .inflate(R.layout.activity_app_host, null)
        return root.findViewById<BottomNavigationView>(R.id.bottom_nav) to
            root.findViewById<NavigationView>(R.id.nav_view)
    }
    /**
     * Two tabs, and the app tab is first.
     *
     * A bar with five items would be the drawer's old contents wearing a
     * bottom bar's clothes: on a phone the labels shrink to unreadable and the
     * dashboard's WebView competes with four native rows for the same row of
     * screen. Two is the count the app's two halves justify.
     */
    @Test
    fun `bottom bar carries exactly the app and dashboard tabs`() {
        val (bottomNav, _) = hostViews()
        val titles = bottomTitles(bottomNav)
        val expected = listOf(
            getString(R.string.tab_app),
            getString(R.string.tab_dashboard),
        )
        assert(titles == expected) {
            "Bottom bar is $titles, expected $expected"
        }
    }
    /**
     * The drawer holds the app half's four screens, in this order.
     *
     * Home first because it is the screen the host opens on; the rest in the
     * order the operator's own workflow reaches them - the log and the settings
     * when something is wrong, the about screen last because it answers a
     * question rather than performing a task.
     */
    @Test
    fun `drawer carries the four app screens and no dashboard row`() {
        val (_, navView) = hostViews()
        val titles = drawerTitles(navView)
        val expected = listOf(
            getString(R.string.nav_home),
            getString(R.string.nav_settings),
            getString(R.string.nav_logs),
            getString(R.string.nav_about),
        )
        assert(titles == expected) {
            "Drawer is $titles, expected $expected"
        }
    }
    /**
     * The dashboard is a tab, not a drawer row.
     *
     * The drawer used to hold it as its last row and used to rebuild a submenu
     * of the dashboard's own sidebar entries on every attach, read from the
     * gateway's own navVisibility setting. That copy could not keep up: the
     * dashboard hides and rearranges those rows from its own Sidebar panel, so
     * a row an operator hid still answered here, and a row they revealed was
     * missing. The dashboard's sidebar is the navigation for its own pages,
     * and the bottom tab is the only way in from the native half.
     */
    @Test
    fun `the dashboard is not a drawer row`() {
        val (_, navView) = hostViews()
        val titles = drawerTitles(navView)
        // Asserted by label, not by string resource: `nav_dashboard` was removed
        // with the other unused strings, so there is no resource left to compare
        // against — but the rule it protected still holds.
        assert(titles.none { it.equals("Dashboard", ignoreCase = true) }) {
            "the dashboard is a bottom tab, not a drawer row"
        }
        assert(navView.menu.size() == 4) {
            "the drawer holds the app half's four screens and nothing else"
        }
    }
    /** The removed collection rows never came back. */
    @Test
    fun `the removed collection rows are not in the menu`() {
        val (_, navView) = hostViews()
        val titles = drawerTitles(navView)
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
    /** The unused import below is kept off by referencing the type once. */
    @Test
    fun `theme wrapper resolves`() {
        View(themedContext())
    }
    private fun getString(resId: Int): String =
        themedContext().getString(resId)
}
