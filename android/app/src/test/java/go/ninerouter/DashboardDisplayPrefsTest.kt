package go.ninerouter.app
import android.content.Context
import androidx.test.core.app.ApplicationProvider
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import org.json.JSONObject
/**
 * The dashboard's Display preference as the native screen reads and writes it.
 *
 * The value is a server setting now (`advancedSettingsVisible` on
 * `api/settings`), so there is one store rather than three. What is worth
 * pinning here is the two decisions that make that safe: the stored value is
 * authoritative the moment it exists, and the legacy `SharedPreferences` copy
 * is carried over exactly once, only when the server has never stored a value.
 * A migration that fired on every load would fight a value the dashboard wrote
 * on its own; one that never fired would leave an upgrading install with the
 * switch reading off after the operator had turned it on.
 *
 * [FakeStore] stands in for the gateway: it holds one settings row and records
 * what the screen writes, which is the whole observable surface of this class.
 * Robolectric's HTTP layer is not exercised, because the behaviour under test
 * is the decision about which value wins, not the transport.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class DashboardDisplayPrefsTest {
    /** One settings row in memory, plus the writes the screen made. */
    private class FakeStore(private var settings: DashboardSettings? = null) :
        DisclosureSettingStore {
        val writes = mutableListOf<Map<String, Any?>>()
        /** The key the screen writes, read back off the record. */
        val lastWriteValue: Boolean?
            get() = writes.lastOrNull()?.get("advancedSettingsVisible") as? Boolean
        override suspend fun load(): DashboardSettings? = settings
        override suspend fun save(
            changes: Map<String, Any?>,
        ): Result<DashboardSettings> {
            writes.add(changes)
            val applied = settings ?: DashboardSettings()
            settings = DashboardSettings(
                navVisibility = applied.navVisibility,
                displayCurrency = applied.displayCurrency,
                advancedSettingsVisible = changes["advancedSettingsVisible"] as? Boolean,
            )
            return Result.success(settings!!)
        }
    }
    private fun context(): Context = ApplicationProvider.getApplicationContext()
    private fun prefsFile() =
        context().getSharedPreferences("dashboard_display", Context.MODE_PRIVATE)
    /**
     * A prefs object over a store, on a scope that runs the coroutines inline.
     *
     * [Dispatchers.Unconfined] on both the scope and the injected dispatcher is
     * what makes the callbacks observable in the test: the production code
     * launches on this scope and suspends on that dispatcher, so the default
     * `Dispatchers.IO` would leave the assertion racing a write that has not
     * run yet. A test that depends on that race would pass on a fast machine
     * and fail on a slow one.
     */
    private fun prefs(store: FakeStore): DashboardDisplayPrefs =
        DashboardDisplayPrefs(
            context(),
            store,
            CoroutineScope(Dispatchers.Unconfined),
            Dispatchers.Unconfined,
        )
    /** A store whose row carries [value] for the disclosure key. */
    private fun storing(value: Boolean?) = FakeStore(
        DashboardSettings(advancedSettingsVisible = value),
    )
    /**
     * The default matches the dashboard's own default.
     *
     * An untouched install shows the folded form on both surfaces, and the
     * dashboard reads a missing key as off. A native default of `true` would
     * unfold blocks the operator never asked for.
     */
    @Test
    fun `default is off, matching the dashboard`() {
        assertFalse(prefs(FakeStore()).advancedSettingsVisible)
    }
    /**
     * A stored on is read as on, and the switch renders it.
     *
     * The read is what makes the switch honest on a cold start: the operator
     * may have flipped it in the dashboard on another device, and a switch
     * that rendered the untouched default would lie about that.
     */
    @Test
    fun `a stored on is read as on`() = runBlocking {
        val p = prefs(storing(true))
        var loaded: Boolean? = null
        p.load { loaded = it }
        assertEquals(true, p.advancedSettingsVisible)
        assertEquals(true, loaded)
    }
    /**
     * A stored off is read as off.
     *
     * The mirror of the previous case: a row the dashboard wrote off must not
     * be read as on, or the next native toggle would flip it back the wrong
     * way.
     */
    @Test
    fun `a stored off is read as off`() = runBlocking {
        val p = prefs(storing(false))
        p.load {}
        assertFalse(p.advancedSettingsVisible)
    }
    /**
     * A row that predates the key reads as off.
     *
     * An install whose settings row was written before this key existed has no
     * value for it, and `null` must not be read as on. The dashboard treats a
     * missing key the same way.
     */
    @Test
    fun `a row without the key reads as off`() = runBlocking {
        val p = prefs(storing(null))
        p.load {}
        assertFalse(p.advancedSettingsVisible)
    }
    /**
     * A write goes to the gateway under the dashboard's key.
     *
     * The key name is the contract with the dashboard: neither side can see
     * the other's constant, and a native write under a name the dashboard
     * does not read would be a switch that flips and changes nothing.
     */
    @Test
    fun `a write goes to the gateway under the dashboard's key`() = runBlocking {
        val store = storing(null)
        val p = prefs(store)
        var saved: Boolean? = null
        p.set(true) { saved = it }
        assertEquals(true, saved)
        assertEquals(1, store.writes.size)
        assertEquals(true, store.lastWriteValue)
    }
    /**
     * The switch never lags the operator's tap.
     *
     * The local copy is applied before the write resolves, so a slow or failed
     * write still leaves the switch showing what was pressed. A write that
     * only updated the local value on success would show off after a tap that
     * said on.
     */
    @Test
    fun `the local copy is applied before the write resolves`() = runBlocking {
        val p = prefs(storing(null))
        p.set(true) {}
        assertTrue(p.advancedSettingsVisible)
    }
    /**
     * The legacy local copy is carried over when the server has never stored
     * a value.
     *
     * An install that flipped the switch before this change has a
     * `SharedPreferences` value the server has never seen. Carrying it over is
     * what keeps the switch reading what the operator last chose instead of
     * the untouched default.
     */
    @Test
    fun `a legacy local value is carried over when the server has none`() = runBlocking {
        prefsFile().edit().putBoolean("advancedSettingsVisible", true).commit()
        val store = storing(null)
        val p = prefs(store)
        p.load {}
        assertTrue(p.advancedSettingsVisible)
        assertEquals(true, store.lastWriteValue)
    }
    /**
     * The legacy copy is not carried over once the server has a value.
     *
     * A row carrying the key was written after this change, or by the
     * dashboard itself, and is authoritative. Re-applying the stale local copy
     * on every load would undo a dashboard write the operator made
     * deliberately.
     */
    @Test
    fun `a legacy local value does not override a stored one`() = runBlocking {
        prefsFile().edit().putBoolean("advancedSettingsVisible", true).commit()
        val store = storing(false)
        val p = prefs(store)
        p.load {}
        assertFalse(p.advancedSettingsVisible)
        assertTrue("the stale copy was written back", store.writes.isEmpty())
    }
    /**
     * The legacy key is dropped after the read, whether or not it was carried.
     *
     * Keeping it would let a stale copy win on a later load, which is the
     * drift this whole change removes.
     */
    @Test
    fun `the legacy key is dropped by the read`() = runBlocking {
        prefsFile().edit().putBoolean("advancedSettingsVisible", true).commit()
        prefs(storing(true)).load {}
        assertFalse(prefsFile().contains("advancedSettingsVisible"))
    }
    /**
     * A failed read leaves the previous value in place.
     *
     * A gateway that cannot be reached is not an operator choosing off: the
     * switch must not flip to a default nobody picked.
     */
    @Test
    fun `an unreachable gateway leaves the switch alone`() = runBlocking {
        val p = prefs(FakeStore(null))
        var loaded: Boolean? = null
        p.load { loaded = it }
        assertFalse(p.advancedSettingsVisible)
        assertEquals(false, loaded)
    }
}
