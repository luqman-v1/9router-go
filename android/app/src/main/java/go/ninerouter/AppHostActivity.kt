package go.ninerouter.app
import android.Manifest
import android.content.res.Configuration
import android.os.Bundle
import android.view.View
import android.widget.ImageView
import androidx.appcompat.widget.PopupMenu
import android.widget.TextView
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.appcompat.app.AppCompatDelegate
import androidx.core.splashscreen.SplashScreen.Companion.installSplashScreen
import androidx.core.view.GravityCompat
import androidx.drawerlayout.widget.DrawerLayout
import androidx.fragment.app.Fragment
import com.google.android.material.dialog.MaterialAlertDialogBuilder
import com.google.android.material.navigation.NavigationView

/**
 * The app's host: one activity, a drawer for navigation, and a fragment
 * container for content.
 *
 * The drawer is the sole navigation surface. Dashboard lives there too:
 * selecting it replaces the host container with a full-screen WebView that
 * carries its own browser bar (back / forward / URL / App-exit) at the
 * bottom. No bottom navigation bar remains.
 */
class AppHostActivity : AppCompatActivity() {

    /**
     * The native screens.
     *
     * Thirteen entries that only ever wrapped a WebView of a dashboard page
     * were removed with their drawer rows: the Dashboard footer opens the
     * dashboard itself, whose sidebar is the real navigation for those pages.
     * What remains is a screen that does something the WebView cannot — the
     * host's own diagnostics, the instances an operator sells, and the three
     * that configure or inspect them.
     */
    enum class AppScreen {
        HOME, SETTINGS, LOGS, ABOUT,
    }

    private lateinit var drawer: DrawerLayout
    private lateinit var navigation: NavigationView
    private lateinit var appBar: View
    private lateinit var appBarMenu: ImageView
    private lateinit var appBarSubtitle: TextView
    private lateinit var appBarSearch: ImageView
    private lateinit var appBarAccount: ImageView

    private var currentScreen = AppScreen.HOME
    private val permissionFlow by lazy { PermissionFlow(this) }

    private val notificationPermissionLauncher =
        registerForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
            if (!granted && permissionFlow.notificationPermanentlyDenied()) {
                runCatching { startActivity(permissionFlow.appSettingsIntent()) }
            }
        }

    override fun onCreate(savedInstanceState: Bundle?) {
        installSplashScreen()
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_app_host)
        drawer = findViewById(R.id.drawer_layout)
        navigation = findViewById(R.id.nav_view)
        appBar = findViewById(R.id.app_bar)
        appBarMenu = findViewById(R.id.app_bar_menu)
        appBarSubtitle = findViewById(R.id.app_bar_subtitle)
        appBarSearch = findViewById(R.id.app_bar_search)
        appBarAccount = findViewById(R.id.app_bar_account)

        appBarMenu.setOnClickListener { drawer.openDrawer(GravityCompat.START) }
        appBarAccount.setOnClickListener { anchor -> showAccountMenu(anchor) }

        appBarSearch.setOnClickListener { anchor ->
            // The dashboard pages carry their own search and page actions
            // inside the WebView's toolbar, so the native app bar's search
            // button opens the drawer for every screen — the same gesture it
            // has always had, not a per-page menu this app would then have to
            // keep in step with the web page.
            drawer.openDrawer(GravityCompat.START)
        }

        navigation.setNavigationItemSelectedListener { item ->
            val screen = when (item.itemId) {
                R.id.nav_home -> AppScreen.HOME
                R.id.nav_settings -> AppScreen.SETTINGS
                R.id.nav_logs -> AppScreen.LOGS
                R.id.nav_about -> AppScreen.ABOUT
                else -> return@setNavigationItemSelectedListener false
            }
            showAppScreen(screen)
            drawer.closeDrawers()
            true
        }
        // The Dashboard shortcut is a pinned footer below the menu, not a menu
        // row: the dashboard is a full-screen surface, not one of the native
        // screens, so it does not belong in the Main group.
        findViewById<View>(R.id.drawer_footer_dashboard).setOnClickListener {
            showDashboard()
            drawer.closeDrawers()
        }
        installGroupSeparators()

        if (savedInstanceState != null) {
            currentScreen = AppScreen.entries[
                savedInstanceState.getInt(STATE_SCREEN, AppScreen.HOME.ordinal)
            ]
            if (savedInstanceState.getBoolean(STATE_DASHBOARD, false)) {
                showDashboard()
            } else {
                showAppScreen(currentScreen, reselect = false)
            }
        } else {
            showAppScreen(AppScreen.HOME)
        }

        if (savedInstanceState == null) {
            // One gateway, one switch. Starting it as the app opens is the
            // default because the app exists to serve it; turning the switch
            // off makes a cold open show a gateway the operator starts by hand.
            if (GatewayConfig(this).startOnAppOpen) GatewayService.start(this)
        }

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

    override fun onSaveInstanceState(outState: Bundle) {
        super.onSaveInstanceState(outState)
        outState.putInt(STATE_SCREEN, currentScreen.ordinal)
        outState.putBoolean(STATE_DASHBOARD, isDashboardVisible())
    }

    // ── Navigation ──────────────────────────────────────────────────────

    private fun isDashboardVisible(): Boolean =
        (supportFragmentManager.findFragmentByTag(TAG_DASHBOARD) as? DashboardFragment)?.isVisible == true

    /** Shows the dashboard full-screen. Replaces the app bar and container. */
    fun showDashboard() {
        appBar.visibility = View.GONE
        val existing = supportFragmentManager.findFragmentByTag(TAG_DASHBOARD) as? DashboardFragment
        val fragment = existing ?: DashboardFragment().also {
            it.onExitListener = { showAppScreen(currentScreen, reselect = true) }
        }
        supportFragmentManager.beginTransaction()
            .replace(R.id.host_container, fragment, TAG_DASHBOARD)
            .commit()
    }

    /** Shows a native app screen, exiting the dashboard if visible. */
    fun showAppScreen(screen: AppScreen, reselect: Boolean = true) {
        currentScreen = screen
        val dash = supportFragmentManager.findFragmentByTag(TAG_DASHBOARD)
        if (dash != null) {
            supportFragmentManager.beginTransaction()
                .remove(dash)
                .commit()
        }
        appBar.visibility = View.VISIBLE
        val screenFragment = fragmentFor(screen)
        supportFragmentManager.beginTransaction()
            .replace(R.id.host_container, screenFragment, TAG_APP)
            .commit()
        if (reselect) {
            val id = when (screen) {
                AppScreen.HOME -> R.id.nav_home
                AppScreen.SETTINGS -> R.id.nav_settings
                AppScreen.LOGS -> R.id.nav_logs
                AppScreen.ABOUT -> R.id.nav_about
            }
            navigation.setCheckedItem(id)
        }
        updateSubtitle(screen)
    }

    private fun fragmentFor(screen: AppScreen): Fragment =
        when (screen) {
            AppScreen.HOME -> HomeFragment()
            AppScreen.SETTINGS -> SettingsFragment()
            AppScreen.LOGS -> LogsFragment()
            AppScreen.ABOUT -> AboutFragment()
        }

    fun updateSubtitle(screen: AppScreen) {
        val res = when (screen) {
            AppScreen.HOME -> R.string.subtitle_home
            AppScreen.SETTINGS -> R.string.subtitle_settings
            AppScreen.LOGS -> R.string.subtitle_logs
            AppScreen.ABOUT -> R.string.subtitle_about
        }
        appBarSubtitle.setText(res)
        // Which screen is actually on screen. A tap that lands on the wrong
        // drawer row looks exactly like a bug in the page it seemed to open,
        // and this line is what tells the two apart without a guess.
        AppLog.i("Nav", "screen=${screen.name}")
    }

    // ── Account menu ────────────────────────────────────────────────────


    /**
     * Draws the drawer's group separators: a line under the brand header and
     * a line at every group boundary (Main / Advanced / System).
     *
     * Material 1.11's NavigationView draws its group dividers from a fixed
     * theme color and the `app:groupDivider` attribute only exists in 1.12+,
     * so the lines are drawn by an ItemDecoration on the menu's RecyclerView
     * instead. Item 0 of that RecyclerView is the header itself, so the first
     * menu row's top edge is the header's underline and every later row whose
     * group differs from its predecessor marks a group boundary.
     */
    private fun installGroupSeparators() {
        val menuView = navigation.findViewById<androidx.recyclerview.widget.RecyclerView>(
            com.google.android.material.R.id.design_navigation_view,
        ) ?: return
        // The presenter also inserts a real 1dp separator *item* (full-width,
        // `?android:attr/listDivider`) at every group boundary; left visible
        // it sits one pixel above the line this draws and reads as a double
        // rule. That item is themed transparent for this drawer (see the
        // DrawerMenu theme overlay on the NavigationView), so the 2dp inset
        // line below is the only separator the operator sees.
        val paint = android.graphics.Paint().apply {
            color = android.graphics.Color.parseColor("#40757575")
            isAntiAlias = true
        }
        val linePx = (2 * resources.displayMetrics.density).toInt()
        val insetPx = (16 * resources.displayMetrics.density).toInt()
        menuView.addItemDecoration(object : androidx.recyclerview.widget.RecyclerView.ItemDecoration() {
            override fun onDraw(
                c: android.graphics.Canvas,
                parent: androidx.recyclerview.widget.RecyclerView,
                state: androidx.recyclerview.widget.RecyclerView.State,
            ) {
                for (i in 0 until parent.childCount) {
                    val child = parent.getChildAt(i)
                    val row = child as? com.google.android.material.internal.NavigationMenuItemView
                    if (row == null) continue
                    val prev = parent.getChildAt(i - 1) as? com.google.android.material.internal.NavigationMenuItemView
                    val isGroupStart = prev == null || row.getItemData().groupId != prev.getItemData().groupId
                    if (!isGroupStart) continue
                    val top = (child.y - linePx).toFloat()
                    c.drawRect(child.x + insetPx, top, child.x + child.width - insetPx, child.y, paint)
                }
            }
        })
    }

    private fun showAccountMenu(anchor: View) {
        val popup = PopupMenu(this, anchor)
        // PopupMenu hides item icons by default. The appcompat variant's
        // popup helper is what draws them, and it reads its `setForceShowIcon`
        // flag at item-inflation time, so the flag has to be set BEFORE
        // `inflate`: set it later and every row was already measured
        // iconless. Only the `mPopup` field is private, so one reflection
        // step reaches the public switch. A failure leaves the menu
        // iconless but working, which is the right degradation: icons are
        // polish, the actions are the feature.
        runCatching {
            val field = androidx.appcompat.widget.PopupMenu::class.java
                .getDeclaredField("mPopup")
            field.isAccessible = true
            val helper = field.get(popup) as androidx.appcompat.view.menu.MenuPopupHelper
            helper.setForceShowIcon(true)
        }.onFailure {
            AppLog.w("AppHost", "forceShowIcon failed", it)
        }
        popup.menuInflater.inflate(R.menu.account_menu, popup.menu)
        tintMenuIcons(popup)
        // The theme item's label and icon name the action, not the current
        // state: in dark mode the menu offers "Switch to light mode" with the
        // light-mode glyph, and vice versa - the same pair the dashboard's
        // account menu shows.
        val themeItem = popup.menu.findItem(R.id.action_theme_toggle)
        val isDarkNow = (resources.configuration.uiMode and
            Configuration.UI_MODE_NIGHT_MASK) == Configuration.UI_MODE_NIGHT_YES
        themeItem.setTitle(
            if (isDarkNow) R.string.action_theme_to_light else R.string.action_theme_to_dark,
        )
        themeItem.setIcon(
            if (isDarkNow) R.drawable.ic_light_mode else R.drawable.ic_dark_mode,
        )
        popup.setOnMenuItemClickListener { item ->
            when (item.itemId) {
                R.id.action_changelog -> {
                    ChangelogDialog().show(supportFragmentManager, TAG_CHANGELOG_DIALOG)
                    true
                }
                R.id.action_donate -> {
                    DonateDialog().show(supportFragmentManager, TAG_DONATE_DIALOG)
                    true
                }
                R.id.action_theme_toggle -> {
                    val isDark = (resources.configuration.uiMode and
                        Configuration.UI_MODE_NIGHT_MASK) == Configuration.UI_MODE_NIGHT_YES
                    AppCompatDelegate.setDefaultNightMode(
                        if (isDark) AppCompatDelegate.MODE_NIGHT_NO
                        else AppCompatDelegate.MODE_NIGHT_YES
                    )
                    true
                }
                // The menu's Exit item is the deliberate version of the back
                // press on Home, so it asks the same question rather than
                // jumping straight to `finishAffinity`: closing the screen
                // and stopping the gateway are two different decisions.
                R.id.action_exit -> {
                    showExitDialog()
                    true
                }
                else -> false
            }
        }
        popup.show()
    }

    /**
     * Re-tints the menu's icons to the app's muted icon colour.
     *
     * The vector drawables carry `android:tint="?attr/colorOnSurfaceVariant"`,
     * which is correct when the app's own Material3 theme inflates them — and
     * wrong when an appcompat PopupMenu inflates them, because its popup
     * context is not the activity's theme, so the attribute does not resolve
     * and the icons keep their raw white fill, which is invisible on the
     * light popup. Re-tinting with a colour resolved against this activity
     * (a Material3 theme, where the attribute always resolves) fixes both
     * themes: the same call yields the muted-on-light colour in day mode and
     * the muted-on-dark one in night mode.
     */
    private fun tintMenuIcons(popup: androidx.appcompat.widget.PopupMenu) {
        val color = com.google.android.material.color.MaterialColors.getColor(
            this,
            com.google.android.material.R.attr.colorOnSurfaceVariant,
            android.graphics.Color.GRAY,
        )
        for (i in 0 until popup.menu.size()) {
            popup.menu.getItem(i).icon?.apply {
                mutate()
                setTint(color)
            }
        }
    }

    @Deprecated("onBackPressed is deprecated but the fragment path has no equivalent yet")
    override fun onBackPressed() {
        val dashboard = supportFragmentManager.findFragmentByTag(TAG_DASHBOARD) as? DashboardFragment
        if (dashboard != null && dashboard.isVisible) {
            if (dashboard.goBack()) return
            // WebView is at its first page: exit the dashboard back to the app.
            showAppScreen(currentScreen, reselect = true)
            return
        }
        // Back on Home is the operator saying they are done, not navigation:
        // Home is the root of the drawer and has nowhere to go back to. Ask
        // the exit question instead of finishing silently, because "close the
        // screen" and "stop the gateway" are different answers and the phone's
        // back gesture carries no way to say which. Every other screen keeps
        // the ordinary back behaviour (return to the previous fragment stack).
        if (currentScreen == AppScreen.HOME && supportFragmentManager.backStackEntryCount == 0) {
            showExitDialog()
            return
        }
        @Suppress("DEPRECATION")
        super.onBackPressed()
    }

    /**
     * Asks whether to leave the app or keep the gateway running.
     *
     * Both answers close the screen: the difference is the service, and the
     * gateway's notification is what tells the operator it is still up. The
     * dialog is not re-shown when one is already on screen, so a double back
     * press cannot stack two.
     */
    private fun showExitDialog() {
        if (supportFragmentManager.findFragmentByTag(TAG_EXIT_DIALOG) != null) return
        ExitDialog().apply {
            onLeave = {
                GatewayService.stop(this@AppHostActivity)
                finishAffinity()
            }
            onBackground = { finishAffinity() }
        }.show(supportFragmentManager, TAG_EXIT_DIALOG)
    }

    private companion object {
        const val TAG_APP = "app"
        const val TAG_DASHBOARD = "dashboard"
        const val TAG_CHANGELOG_DIALOG = "dialog_changelog"
        const val TAG_DONATE_DIALOG = "dialog_donate"
        const val TAG_EXIT_DIALOG = "dialog_exit"
        const val STATE_DASHBOARD = "host.dashboard"
        const val STATE_SCREEN = "host.screen"
    }
}
