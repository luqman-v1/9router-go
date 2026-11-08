package go.ninerouter.app
import android.Manifest
import android.net.Uri
import android.os.PowerManager
import androidx.appcompat.view.ContextThemeWrapper
import androidx.test.core.app.ApplicationProvider
import go.ninerouter.app.R
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
/**
 * The permission decisions, which are the part that goes wrong silently.
 *
 * Both grants the gateway needs have an OEM default worse than the platform's
 * own: on the device this was written against, notifications were held at NONE
 * until the app was asked, and battery optimization suspended the child while
 * the service still looked alive. Neither failure announces itself, so the
 * decision logic - ask, explain first, or Settings only - is what the tests
 * have to pin, and the activity that shows the outcome is not.
 *
 * Driven through a plain Context where the state allows it, because
 * `shouldShowRequestPermissionRationale` is an Activity method: the rationale
 * and permanent-denial cases go through a real activity, the rest do not need
 * one.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class PermissionFlowTest {
    private fun context() = ContextThemeWrapper(
        RuntimeEnvironment.getApplication(),
        R.style.AppTheme,
    )

    private fun packageName(): String =
        ApplicationProvider.getApplicationContext<android.content.Context>().packageName

    private fun powerManager(): android.os.PowerManager =
        ApplicationProvider.getApplicationContext<android.content.Context>()
            .getSystemService(PowerManager::class.java)

    private fun shadowPowerManager() = shadowOf(powerManager())

    private fun host() =
        Robolectric.buildActivity(AppHostActivity::class.java).setup().get()

    /**
     * The notification permission is needed on a fresh install, which is the
     * state the whole ask-on-open path exists for.
     */
    @Test
    fun `notification permission is needed before it is granted`() {
        assert(PermissionFlow(context()).needsNotificationPermission()) {
            "the flow reports nothing to ask for on a fresh install"
        }
    }

    /**
     * Below API 33 the permission is granted at install time.
     *
     * Requesting it on an older device throws, and an app that throws on open
     * does not open. The guard is on the SDK_INT rather than the permission's
     * existence, which is the check that survives a manifest merge.
     */
    @Test
    @Config(sdk = [30])
    fun `notification permission is not needed below api 33`() {
        assert(!PermissionFlow(context()).needsNotificationPermission()) {
            "the flow wants a runtime grant on a device that grants it at install"
        }
    }

    /**
     * A granted permission is nothing to ask for.
     *
     * The app-default state on this OEM build is NONE, so the grant is the
     * only thing that stops the dialog; a flow that keeps asking afterwards
     * puts a dialog in front of the operator on every open.
     */
    @Test
    fun `granted notification permission is not needed`() {
        shadowOf(RuntimeEnvironment.getApplication())
            .grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        assert(!PermissionFlow(context()).needsNotificationPermission()) {
            "the flow still wants the permission after it was granted"
        }
    }

    /**
     * A first ask is not a rationale.
     *
     * `shouldShowRequestPermissionRationale` is false on a first ask - there
     * is nothing to explain yet - and true only after a denial. A flow that
     * treated the first ask as a rationale would explain a permission the
     * operator has never refused.
     */
    @Test
    fun `no rationale is owed on a first ask`() {
        assert(!PermissionFlow(host()).needsNotificationRationale()) {
            "the flow shows a rationale before the operator has refused anything"
        }
    }

    /**
     * A permanent denial is not a rationale, and not an ask either.
     *
     * The "don't ask again" state: the platform has stopped showing the
     * dialog, so the only place the grant can be given is the app's Settings
     * page. A flow that keeps asking in this state shows a dialog that
     * immediately dismisses itself, which reads as a broken button.
     *
     * Robolectric's `denyPermissions` models exactly this state: the grant is
     * unheld and the platform reports no rationale owed, which is the
     * combination a permanent denial leaves behind. The first-denial state
     * (denied, rationale owed) is not modelled by the framework and so is not
     * asserted here - the branch that handles it is the same
     * `shouldShowRequestPermissionRationale` read the platform performs.
     */
    @Test
    fun `permanent denial is detected`() {
        val activity = host()
        shadowOf(activity).denyPermissions(Manifest.permission.POST_NOTIFICATIONS)
        assert(!PermissionFlow(activity).needsNotificationRationale()) {
            "the flow owes a rationale in a state where the platform will not show one"
        }
        assert(PermissionFlow(activity).notificationPermanentlyDenied()) {
            "the flow keeps asking after the platform has stopped showing the dialog"
        }
    }

    /**
     * The app's Settings page, which is the only route out of a permanent
     * denial.
     *
     * Scoped by the `package:` scheme: without it the intent either throws or
     * resolves to a chooser of every app that can handle the action.
     */
    @Test
    fun `app settings intent names this app`() {
        val data = PermissionFlow(context()).appSettingsIntent().data
            ?: error("the settings intent carries no Uri")
        assert(data.scheme == "package") { "expected the package: scheme, got $data" }
        assert(data.schemeSpecificPart == packageName()) {
            "the settings page targets ${data.schemeSpecificPart}, not this app"
        }
    }

    /**
     * A fresh install is not exempt from battery optimization.
     *
     * The observed starting state, not an assumption: `dumpsys deviceidle
     * whitelist` on the device this was written against returned nothing for
     * this package, and an OEM build that exempted everything by default
     * would make the whole exemption request a no-op.
     */
    @Test
    fun `fresh install is not battery exempt`() {
        assert(!PermissionFlow(context()).isBatteryExempt()) {
            "the app starts out exempt, which no OEM build grants by default"
        }
    }

    /**
     * The exemption, once granted, is reported as granted.
     *
     * The point of reading the state live rather than caching it: the
     * operator grants it in a system dialog, comes back to the settings
     * screen, and the row has to say so without the app having tracked the
     * dialog's result.
     */
    @Test
    fun `granted exemption is reported as exempt`() {
        shadowPowerManager().setIgnoringBatteryOptimizations(packageName(), true)
        assert(PermissionFlow(context()).isBatteryExempt()) {
            "the app is exempt but the row would say it is not"
        }
    }

    /**
     * A revoked exemption is reported as not exempt.
     *
     * The operator can revoke it from Settings without opening the app, and a
     * cached "yes" would have the row promising survival while the platform
     * is killing the child.
     */
    @Test
    fun `revoked exemption is reported as not exempt`() {
        shadowPowerManager().setIgnoringBatteryOptimizations(packageName(), true)
        shadowPowerManager().setIgnoringBatteryOptimizations(packageName(), false)
        assert(!PermissionFlow(context()).isBatteryExempt()) {
            "the exemption was revoked but the row still reports it"
        }
    }

    /**
     * Both battery intents name this app.
     *
     * The dialog is scoped to one app by its `package:` Uri; a Uri without
     * the scheme throws on several OEM builds, and the settings page is the
     * fallback for the builds that ship without the dialog.
     */
    @Test
    fun `battery intents are scoped to this app`() {
        val flow = PermissionFlow(context())
        for (intent in listOf(flow.batteryExemptIntent(), flow.batterySettingsIntent())) {
            val data = intent.data ?: error("a battery intent carries no Uri")
            assert(data.scheme == "package") { "expected the package: scheme, got $data" }
            assert(data.schemeSpecificPart == packageName()) {
                "the intent targets ${data.schemeSpecificPart}, not this app"
            }
        }
    }

    /**
     * Both battery intents carry the system's own action.
     *
     * Pinned so a future edit does not swap the system dialog - which names
     * this app and says what it is for - for a plain settings jump the
     * operator has to find their way through, or the other way round for the
     * always-allowed fallback. Whether an activity answers them is the
     * device's business, not this test's: Robolectric resolves the Settings
     * activity but not every OEM's, so a resolution assertion here would be
     * testing the framework's manifest rather than the app's intent.
     */
    @Test
    fun `battery intents use the system actions`() {
        val flow = PermissionFlow(context())
        assert(
            flow.batteryExemptIntent().action ==
                android.provider.Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS,
        ) { "the exemption dialog is not the system's own" }
        assert(
            flow.batterySettingsIntent().action ==
                android.provider.Settings.ACTION_APPLICATION_DETAILS_SETTINGS,
        ) { "the fallback is not the app-details page" }
    }

    /**
     * The exemption Uri survives a string round-trip, which is what an Intent
     * does when it crosses a process boundary.
     *
     * `Uri.fromParts` is the correct constructor: `Uri.parse` of a bare
     * package name yields a Uri with no scheme, which the Settings activity
     * rejects.
     */
    @Test
    fun `battery exempt uri survives a string round-trip`() {
        val original = PermissionFlow(context()).batteryExemptIntent().data!!
        val parsed = Uri.parse(original.toString())
        assert(parsed.scheme == "package") { "round-trip lost the scheme: $parsed" }
        assert(parsed.schemeSpecificPart == packageName()) { "round-trip lost the target: $parsed" }
    }

    /**
     * The exemption dialog's action is the system's own.
     *
     * Pinned so a future edit does not replace the system dialog - which
     * names this app and says what it is for - with a plain settings jump the
     * operator has to find their way through.
     */
    @Test
    fun `exempt request uses the system dialog action`() {
        val action = PermissionFlow(context()).batteryExemptIntent().action
        assert(action == android.provider.Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS) {
            "unexpected action $action"
        }
    }
}
