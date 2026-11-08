package go.ninerouter.app
import android.content.Context
import android.content.SharedPreferences
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
/**
 * The dashboard's Display preference — whether the heavy Settings blocks are
 * unfolded — read and written through the gateway's settings row.
 *
 * It used to be a browser `localStorage` key mirrored into `SharedPreferences`
 * and pushed into the dashboard's WebView, which meant three copies of one
 * value: the app could not say what it was before the dashboard tab had been
 * opened, and an operator who set it on a desktop lost it on their phone. It
 * is a server setting now (`advancedSettingsVisible` on `api/settings`), so the
 * native switch, the dashboard's own switch, and any other device all read and
 * write one value.
 *
 * What is left of the old store is a one-time migration: an install that
 * flipped the switch before this change has a `localStorage` value the server
 * has never seen. [migrateLocal] carries it into the settings row once and
 * then clears it, so the old key cannot resurrect a stale value on a later
 * load.
 */
class DashboardDisplayPrefs(
    context: Context,
    private val store: DisclosureSettingStore,
    private val scope: CoroutineScope,
    private val io: CoroutineDispatcher = Dispatchers.IO,
) {
    private val prefs: SharedPreferences =
        context.getSharedPreferences("dashboard_display", Context.MODE_PRIVATE)
    /**
     * The stored value, or false when it has not been read yet.
     *
     * False is what an untouched install shows, matching the dashboard's own
     * default: the heavy blocks stay folded until an operator asks for them.
     * The switch renders from this before the first load resolves, which is
     * what keeps a cold start honest rather than blank.
     */
    var advancedSettingsVisible: Boolean = false
        private set
    /**
     * Reads the stored value from the gateway and applies it to
     * [advancedSettingsVisible].
     *
     * [onLoaded] runs on the main thread once the read resolves, whether it
     * succeeded or not: a failure leaves the previous value in place rather
     * than flipping the switch to a default the operator never chose.
     */
    fun load(onLoaded: (Boolean) -> Unit = {}) {
        scope.launch {
            val loaded = withContext(io) { store.load() }
            if (loaded != null) {
                advancedSettingsVisible = loaded.advancedSettingsVisible ?: false
                // An install upgrading from the SharedPreferences version has a
                // local copy the server has never seen. It is carried over
                // after the stored value is applied, so the switch shows what
                // the operator last chose rather than the untouched default.
                migrateLocal(loaded.advancedSettingsVisible)
            }
            onLoaded(advancedSettingsVisible)
        }
    }
    /**
     * Writes [value] to the gateway.
     *
     * The local copy is updated first so the switch never lags behind the
     * operator's tap; the write is a read-modify-write against the stored row
     * (see [DashboardSettingsStore.save]), so a value the dashboard set under
     * a name this screen does not render survives it.
     */
    fun set(value: Boolean, onSaved: (Boolean) -> Unit = {}) {
        advancedSettingsVisible = value
        scope.launch {
            val result = withContext(io) {
                store.save(mapOf("advancedSettingsVisible" to value))
            }
            onSaved(result.isSuccess)
        }
    }
    /**
     * Carries the legacy `SharedPreferences` value into the settings row, once.
     *
     * Only when the server has never stored one: a row that carries the key
     * was written after this change (or by the dashboard itself) and is
     * authoritative. The old implementation pushed `SharedPreferences` into
     * the dashboard's `localStorage` on every page load, so that copy is the
     * value the operator last saw on either surface, and it is what an install
     * upgrading from that version has.
     *
     * The key is then dropped: keeping it would let a stale copy win on a
     * later load, which is the drift this whole change removes.
     */
    fun migrateLocal(serverValue: Boolean?) {
        val hasPrevious = prefs.contains(KEY_ADVANCED_SETTINGS)
        val previous = prefs.getBoolean(KEY_ADVANCED_SETTINGS, false)
        prefs.edit().remove(KEY_ADVANCED_SETTINGS).apply()
        // No legacy copy, or the server already has a value: nothing to carry.
        if (!hasPrevious || serverValue != null) return
        // The local copy is updated first so the switch never lags behind the
        // migration write, and so a failed write still shows what the
        // operator last chose on the old implementation.
        advancedSettingsVisible = previous
        set(previous)
    }
    /** True when the legacy `SharedPreferences` copy has not been carried over yet. */
    fun hasLocalValue(): Boolean = prefs.contains(KEY_ADVANCED_SETTINGS)
    private companion object {
        const val KEY_ADVANCED_SETTINGS = "advancedSettingsVisible"
    }
}
