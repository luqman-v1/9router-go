package go.ninerouter.app
import android.Manifest
import android.os.Bundle
import android.view.View
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.core.splashscreen.SplashScreen.Companion.installSplashScreen
import androidx.core.view.GravityCompat
import androidx.drawerlayout.widget.DrawerLayout
import androidx.fragment.app.Fragment
import com.google.android.material.appbar.MaterialToolbar
import com.google.android.material.bottomnavigation.BottomNavigationView
import com.google.android.material.dialog.MaterialAlertDialogBuilder
import com.google.android.material.navigation.NavigationView
/**
 * The app's host: one activity, two tabs, and a drawer inside the first.
 *
 * The bottom bar is the app's top-level switch, not a menu of every screen.
 * Two items, because there are two surfaces here and nothing else belongs at
 * that level: **App** is the native half - Home, Settings, Logs, About, reached
 * with the drawer inside that tab - and **Dashboard** is the gateway's own
 * Svelte bundle in a WebView. A bar with five items would be a menu wearing a
 * bottom bar's clothes, and on a phone the labels shrink to unreadable.
 *
 * Both tabs swap content into one container with `replace()`, so the fragment
 * for the tab the operator left is destroyed: the dashboard WebView is
 * re-created and reloads the gateway on every return to that tab. That is
 * accepted rather than worked around - a hidden WebView kept alive across a tab
 * switch holds a renderer and a socket for a screen nobody is looking at, and
 * the reload is what re-reads state the gateway may have changed meanwhile.
 * The reason this is one host and not two activities is the shared app bar and
 * drawer, not state retention.
 *
 * The drawer is scoped by tab rather than absent from the dashboard. On the
 * dashboard tab there is no hamburger to open it, so the operator can never
 * reach it there, which is the same outcome a second root would buy at the
 * cost of a second NavigationView and a second menu reference.
 */
class AppHostActivity : AppCompatActivity() {
    /** The four screens the app half holds. */
    enum class AppScreen { HOME, SETTINGS, LOGS, ABOUT }
    private lateinit var drawer: DrawerLayout
    private lateinit var navigation: NavigationView
    private lateinit var appBar: MaterialToolbar
    private lateinit var bottomNav: BottomNavigationView
    /**
     * Which app screen is showing. Kept as a field because the drawer's
     * checked row has to survive a tab switch away and back, and re-deriving
     * it from the fragment manager would need a tag per screen.
     */
    private var currentScreen = AppScreen.HOME
    /**
     * The dashboard tab's fragment, created once and reused. Null until the
     * dashboard is first opened, because a WebView that is built on a cold
     * start is a WebView booting the gateway for an operator who asked for
     * Home.
     */
    private var dashboardFragment: DashboardFragment? = null
    /**
     * The permission decision, which the activity owns and [PermissionFlow]
     * answers.
     *
     * Lazy because the activity is not a valid `Context` for
     * `shouldShowRequestPermissionRationale` until after `onCreate` has run,
     * and this is read from inside that call.
     */
    private val permissionFlow by lazy { PermissionFlow(this) }
    /**
     * Asks for the notification permission on a cold open, with a rationale
     * first when the operator has already refused once.
     *
     * Registered as a field rather than a local because the callback has to
     * outlive the call that registered it: `registerForActivityResult` is
     * only legal before the activity reaches STARTED, and a launcher created
     * inside this method would be registered too late.
     */
    private val notificationPermissionLauncher =
        registerForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
            // A permanent denial is the only state worth reacting to: the
            // platform has stopped showing the dialog, so only the app's
            // Settings page can grant it now. A plain denial is left alone -
            // the next open asks again, which is the platform's own rule.
            if (!granted && permissionFlow.notificationPermanentlyDenied()) {
                runCatching { startActivity(permissionFlow.appSettingsIntent()) }
            }
        }
    override fun onCreate(savedInstanceState: Bundle?) {
        // Draws the brand splash before the first frame, and hands the window
        // to the real theme on exit. It has to run before `super.onCreate`:
        // the platform reads the starting theme from the window, and after the
        // super call the window already carries the post-splash theme.
        //
        // `setKeepOnScreenCondition` is deliberately not used. The splash
        // exits when the activity's first frame is ready, which is the moment
        // the host is about to draw - and the gateway binary boots on a worker
        // behind this activity, not on the main thread. Holding the splash
        // until the gateway answers would show the operator a static orange
        // screen for the whole boot, which is a slower way to learn nothing.
        installSplashScreen()
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_app_host)
        drawer = findViewById(R.id.drawer_layout)
        navigation = findViewById(R.id.nav_view)
        appBar = findViewById(R.id.app_bar)
        bottomNav = findViewById(R.id.bottom_nav)
        // The app bar's hamburger opens the drawer, and the drawer's rows pick
        // a screen in this tab. One listener for both because they are the same
        // navigation surface: the drawer is the app half's menu.
        //
        // The icon is set here rather than left to the layout's
        // `navigationIcon="@null"`: that attribute makes the button absent
        // rather than invisible, and a setOnClickListener on a button that is
        // not drawn is a listener nothing can reach. NavDrawer.attach used to
        // draw it per screen; the host owns one bar now, so it draws it once.
        appBar.setNavigationIcon(R.drawable.ic_nav_menu)
        appBar.setNavigationOnClickListener { drawer.openDrawer(GravityCompat.START) }
        navigation.setNavigationItemSelectedListener { item ->
            when (item.itemId) {
                R.id.nav_home -> showAppScreen(AppScreen.HOME)
                R.id.nav_settings -> showAppScreen(AppScreen.SETTINGS)
                R.id.nav_logs -> showAppScreen(AppScreen.LOGS)
                R.id.nav_about -> showAppScreen(AppScreen.ABOUT)
                else -> return@setNavigationItemSelectedListener false
            }
            drawer.closeDrawers()
            true
        }
        // A tap and a programmatic selection both fire the bottom bar's
        // selected listener, and the listener calls back into selectTab:
        // selecting a tab sets the id that selects it, which recurses until
        // the stack is gone. Material dispatches even when the id already
        // holds that value, so comparing ids does not break the cycle;
        // detaching the listener for the duration of the assignment does, and
        // that is what selectTab does before it sets the id.
        attachBottomNavListener()
        // A configuration change rebuilds the host, so the tab the operator was
        // on is restored rather than dropped back to Home. The fragment for
        // each screen is re-created by the fragment manager from the saved
        // state; only the host's own bookkeeping has to be set back.
        if (savedInstanceState != null) {
            currentScreen = AppScreen.entries[
                savedInstanceState.getInt(STATE_SCREEN, AppScreen.HOME.ordinal)
            ]
            selectTab(savedInstanceState.getInt(STATE_TAB, TAB_APP), reselect = false)
        } else {
            showAppScreen(AppScreen.HOME)
        }
        // Start on open, unless the operator turned it off.
        //
        // The dashboard tab starts the gateway on its own, which is why a cold
        // open used to be the only way to get one: the app opened on Home, and
        // Home showed a System section full of dashes until the operator found
        // the dashboard tab or pressed Run. The host is the one component that
        // runs on every open regardless of which tab is picked, so this is
        // where the default lives.
        //
        // Saved state is not checked for: a rotation is not a new open, and
        // startGateway() is a no-op while the child is alive, so the guard
        // costs nothing and avoids asking for a foreground service on a path
        // that never wanted one.
        if (savedInstanceState == null && GatewayConfig(this).startOnAppOpen) {
            GatewayService.start(this)
        }
        // Ask for the notification permission before anything depends on it.
        //
        // The foreground service's notification is the only visible proof the
        // gateway is running - "gateway connected" on a device is that row in
        // the notification panel, and the boot start is unusable without it:
        // an operator who granted nothing sees the gateway start after a
        // reboot with nothing anywhere saying so. Android 13+ blocks the
        // notification until POST_NOTIFICATIONS is granted, and the app-level
        // default on an OEM build like this one's is NONE for an app that has
        // never been asked, which is exactly what was measured here: four
        // notifications posted, four blocked, importance=NONE, userSet=false.
        //
        // This runs on every open rather than once: the dialog appears only
        // while the permission is still undecided, and a denial that is not
        // "don't ask again" leaves the operator able to grant it from Settings
        // later, at which point the next open asks again. Two denials end it,
        // which is the platform's own rule.
        //
        // The rationale is shown before the system dialog when the operator
        // has already refused once: `shouldShowRequestPermissionRationale`
        // is true only in that state, and re-asking with no explanation is
        // how an operator ends up tapping "Don't allow" a second time and
        // locking themselves out of the notification for good. The dialog's
        // Continue button is what launches the request, so the system prompt
        // is always preceded by a sentence saying what it buys.
        //
        // A permanent denial sends the operator to the app's Settings page,
        // which is the only place the grant can be given once the platform
        // has stopped asking. Nothing in the app retries after that: the
        // request code is never delivered to a handler, and re-launching
        // would only produce the dialog that immediately dismisses itself.
        if (savedInstanceState == null) requestNotificationPermissionIfNeeded()
    }
    private fun requestNotificationPermissionIfNeeded() {
        if (!permissionFlow.needsNotificationPermission()) return
        if (permissionFlow.needsNotificationRationale()) {
            showNotificationRationale()
        } else {
            notificationPermissionLauncher.launch(Manifest.permission.POST_NOTIFICATIONS)
        }
    }
    /**
     * The pre-request explanation, shown only after a first denial.
     *
     * The message names the consequence rather than the permission: the
     * operator's problem is that they cannot see whether the gateway is
     * running, and "allow notifications" on its own does not say so.
     */
    private fun showNotificationRationale() {
        MaterialAlertDialogBuilder(this)
            .setTitle(R.string.notification_permission_title)
            .setMessage(R.string.notification_permission_rationale)
            .setPositiveButton(R.string.notification_permission_continue) { _, _ ->
                notificationPermissionLauncher.launch(Manifest.permission.POST_NOTIFICATIONS)
            }
            .setNegativeButton(R.string.cancel, null)
            .show()
    }
    /**
     * The bottom bar's tap handler, as a method so selectTab can take it off
     * and put it back around a programmatic selection.
     */
    private fun attachBottomNavListener() {
        bottomNav.setOnItemSelectedListener { item ->
            when (item.itemId) {
                R.id.tab_app -> selectTab(TAB_APP)
                R.id.tab_dashboard -> selectTab(TAB_DASHBOARD)
                else -> return@setOnItemSelectedListener false
            }
            true
        }
    }
    override fun onSaveInstanceState(outState: Bundle) {
        super.onSaveInstanceState(outState)
        outState.putInt(STATE_SCREEN, currentScreen.ordinal)
        outState.putInt(STATE_TAB, bottomNav.selectedItemId.let {
            if (it == R.id.tab_dashboard) TAB_DASHBOARD else TAB_APP
        })
    }
    /**
     * Switches the bottom bar's tab, and with it the content in the container.
     *
     * The app bar follows the tab rather than the screen: it belongs to the app
     * half, and on the dashboard tab the dashboard's own top bar is the only
     * bar - see the note in fragment_dashboard.xml for why a native bar there
     * stole the dashboard's hamburger.
     */
    private fun selectTab(tab: Int, reselect: Boolean = true) {
        if (tab == TAB_DASHBOARD) {
            appBar.visibility = View.GONE
            if (dashboardFragment == null) {
                dashboardFragment = DashboardFragment()
            }
            dashboardFragment?.let { fragment ->
                supportFragmentManager.beginTransaction()
                    .replace(R.id.host_container, fragment, TAG_DASHBOARD)
                    .commit()
            }
        } else {
            appBar.visibility = View.VISIBLE
            supportFragmentManager.beginTransaction()
                .replace(R.id.host_container, fragmentFor(currentScreen), TAG_APP)
                .commit()
            syncDrawerRow()
        }
        // Selecting the tab sets the bar's id, which fires the bar's selected
        // listener, which calls back into this method - the cycle that
        // StackOverflowError'd the first dashboard tap. Material dispatches
        // even when the id is unchanged, so an id comparison does not stop it;
        // detaching the listener for the assignment does.
        if (reselect) {
            val id = if (tab == TAB_DASHBOARD) R.id.tab_dashboard else R.id.tab_app
            bottomNav.setOnItemSelectedListener(null)
            bottomNav.selectedItemId = id
            attachBottomNavListener()
        }
    }
    /** Shows one of the app half's four screens. Called from the drawer. */
    fun showAppScreen(screen: AppScreen) {
        currentScreen = screen
        selectTab(TAB_APP, reselect = true)
    }
    /**
     * Marks the drawer row for the screen that is showing.
     *
     * The group is single-choice, so setting the checked id clears the rest;
     * without this the row the operator tapped the first time stays checked
     * after they navigate on to another screen.
     */
    private fun syncDrawerRow() {
        val id = when (currentScreen) {
            AppScreen.HOME -> R.id.nav_home
            AppScreen.SETTINGS -> R.id.nav_settings
            AppScreen.LOGS -> R.id.nav_logs
            AppScreen.ABOUT -> R.id.nav_about
        }
        navigation.setCheckedItem(id)
    }
    private fun fragmentFor(screen: AppScreen): Fragment =
        when (screen) {
            AppScreen.HOME -> HomeFragment()
            AppScreen.SETTINGS -> SettingsFragment()
            AppScreen.LOGS -> LogsFragment()
            AppScreen.ABOUT -> AboutFragment()
        }
    /**
     * Back leaves the dashboard's own history before it leaves the app.
     *
     * The dashboard is a single-page app with its own routing, so its back
     * stack is the operator's; an app that intercepted the gesture before the
     * WebView saw it dropped them out of the gateway on a tap they meant as
     * "back one page". On the app tab, back is the host's own behaviour.
     */
    @Deprecated("onBackPressed is deprecated but the fragment path has no equivalent yet")
    override fun onBackPressed() {
        val dashboard = supportFragmentManager.findFragmentByTag(TAG_DASHBOARD) as? DashboardFragment
        if (dashboard != null && dashboard.isVisible && dashboard.goBack()) return
        @Suppress("DEPRECATION")
        super.onBackPressed()
    }
    private companion object {
        const val TAB_APP = 0
        const val TAB_DASHBOARD = 1
        const val TAG_APP = "app"
        const val TAG_DASHBOARD = "dashboard"
        const val STATE_TAB = "host.tab"
        const val STATE_SCREEN = "host.screen"
    }
}
