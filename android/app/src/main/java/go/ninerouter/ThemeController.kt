package go.ninerouter.app

import android.app.Application
import android.content.Context
import android.content.SharedPreferences
import androidx.appcompat.app.AppCompatDelegate

/**
 * The app's own theme preference: follow the system, or pin one side.
 *
 * The dashboard's `theme` setting is a separate thing and is deliberately not
 * written from here. The app cannot reach it — `GET/PUT /api/settings` needs the
 * dashboard session cookie, which is `HttpOnly` and so invisible to both
 * JavaScript and the host app (`internal/auth/session.go`), and the CLI token
 * the native screens use is rejected there. So the switcher changes the app and
 * reports the dashboard's own setting as read-only information, which is what
 * [dashboardThemeNote] is for.
 */
class ThemeController(context: Context) {
    private val prefs: SharedPreferences =
        context.getSharedPreferences("app_theme", Context.MODE_PRIVATE)

    /**
     * The stored mode, one of [MODE_SYSTEM], [MODE_LIGHT], [MODE_DARK].
     *
     * An unknown stored value falls back to [MODE_SYSTEM] rather than to dark:
     * the operator asked the OS, and honouring a stale value they can no longer
     * see in the UI is worse than following the system.
     */
    var mode: String
        get() = prefs.getString(KEY_MODE, MODE_SYSTEM) ?: MODE_SYSTEM
        set(value) {
            if (value !in setOf(MODE_SYSTEM, MODE_LIGHT, MODE_DARK)) return
            prefs.edit().putString(KEY_MODE, value).apply()
        }

    /** Applies the stored mode to the process. Safe to call more than once. */
    fun apply() {
        AppCompatDelegate.setDefaultNightMode(
            when (mode) {
                MODE_LIGHT -> AppCompatDelegate.MODE_NIGHT_NO
                MODE_DARK -> AppCompatDelegate.MODE_NIGHT_YES
                else -> AppCompatDelegate.MODE_NIGHT_FOLLOW_SYSTEM
            },
        )
    }

    /** What the Settings screen prints beside the switcher. */
    fun dashboardThemeNote(): String = when (mode) {
        MODE_LIGHT -> "Dashboard keeps its own theme. Set it in Dashboard \u2192 Settings."
        MODE_DARK -> "Dashboard keeps its own theme. Set it in Dashboard \u2192 Settings."
        else -> "Dashboard keeps its own theme. Set it in Dashboard \u2192 Settings."
    }

    companion object {
        const val MODE_SYSTEM = "system"
        const val MODE_LIGHT = "light"
        const val MODE_DARK = "dark"
        private const val KEY_MODE = "mode"

        /** The three choices, in the order the switcher draws them. */
        val choices: List<String> = listOf(MODE_SYSTEM, MODE_LIGHT, MODE_DARK)

        /** The label for a mode, for a UI that has to print it. */
        fun labelFor(mode: String): String = when (mode) {
            MODE_LIGHT -> "Light"
            MODE_DARK -> "Dark"
            else -> "System"
        }
    }
}

/**
 * Applies the theme preference before any activity is created.
 *
 * A per-activity call would work too, but there are fifteen activities and the
 * choice has to be read once at process start to be right: an activity that
 * reads it after `super.onCreate` has already inflated the wrong theme's
 * attributes, which on this app means the dark surface colours for the
 * half-second before the activity recreates itself.
 */
class App : Application() {
    override fun onCreate() {
        super.onCreate()
        // Before anything can log: a line written before the writer has a file
        // is a line the operator never sees, and the first lines of a boot are
        // the ones that explain why the boot went wrong.
        AppLog.install(filesDir)
        ThemeController(this).apply()
        // A crash with the default handler leaves the stack only on the
        // device's own logcat ring buffer, which a phone OEM trims within
        // minutes and which nobody can read after the fact. Writing every
        // uncaught throwable to the app log file means the next report of
        // "halaman X force close" arrives with the line that caused it.
        // The chain is kept so the platform still does its own death — this
        // records, it does not swallow.
        val previous = Thread.getDefaultUncaughtExceptionHandler()
        Thread.setDefaultUncaughtExceptionHandler { thread, error ->
            AppLog.e("Crash", "uncaught on ${thread.name}: ${error}", error)
            previous?.uncaughtException(thread, error)
        }
    }
}
