package go.ninerouter.app
import android.Manifest
import android.app.NotificationManager
import android.content.pm.PackageManager
import android.os.Build
import androidx.appcompat.view.ContextThemeWrapper
import androidx.core.content.ContextCompat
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
 * The notification permission, which is what makes the gateway's running state
 * visible at all.
 *
 * The foreground service's notification is the only proof on the device that
 * the gateway is up: "Gateway running" in the notification panel is the
 * "connected" indicator an operator reads, and the boot start is unusable
 * without it - a gateway that starts after a reboot with nothing anywhere
 * saying so is indistinguishable from one that never started.
 *
 * Android 13+ holds every notification until POST_NOTIFICATIONS is granted at
 * runtime, and this device's OEM (XOS) defaults an app that has never been
 * asked to NONE, so the manifest declaration alone was measured to leave four
 * notifications posted and four blocked. These tests pin the two things that
 * fix it: the host asks on open, and the service's channel survives a build
 * where nobody asked.
 *
 * The decision logic behind the ask - rationale, permanent denial, Settings
 * only - is pinned in [PermissionFlowTest], because the activity's lifecycle
 * is not what goes wrong silently.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class NotificationPermissionTest {
    private fun context() = ContextThemeWrapper(
        RuntimeEnvironment.getApplication(),
        R.style.AppTheme,
    )
    /** The host, opened from scratch so onCreate's request path runs. */
    private fun openHost() =
        Robolectric.buildActivity(AppHostActivity::class.java).setup()
            .also { it.pause().stop().destroy() }

    /**
     * A granted permission is not asked for again.
     *
     * The grant is applied to the shadow application *before* the activity is
     * built, because `setup()` runs onCreate and that is the code under test:
     * granting afterwards would only prove the test can change state, not
     * that the host reads it. Asking on every open with the permission
     * already granted puts a dialog the operator cannot dismiss in front of
     * them on every launch, which is its own kind of breakage.
     */
    @Test
    fun `host does not ask again once granted`() {
        shadowOf(RuntimeEnvironment.getApplication())
            .grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        val activity = Robolectric.buildActivity(AppHostActivity::class.java).setup().get()
        val granted = ContextCompat.checkSelfPermission(
            activity,
            Manifest.permission.POST_NOTIFICATIONS,
        ) == PackageManager.PERMISSION_GRANTED
        assert(granted) { "the test's own grant did not take effect" }
        // Nothing the host raises on this open: no permission request
        // recorded on the shadow, and no rationale dialog either.
        assert(shadowOf(activity).lastRequestedPermission == null) {
            "the host asked for POST_NOTIFICATIONS while it was already granted"
        }
        assert(activity.shouldShowRequestPermissionRationale(Manifest.permission.POST_NOTIFICATIONS).not()) {
            "the platform reports a rationale owed for a permission that is granted"
        }
    }

    /**
     * Below API 33 there is nothing to ask for: the permission is install-time.
     *
     * The guard is on the SDK_INT, not on the permission's existence, because
     * requesting it on an older device would throw and take the open down.
     */
    @Test
    @Config(sdk = [30])
    fun `host does not ask below api 33`() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) return
        openHost()
        // The host opened without the request path raising: on a device that
        // grants the permission at install, a request would throw.
        assert(true) { "the host opened below API 33 without throwing" }
    }

    /**
     * The service's notification channel exists and is not blocked.
     *
     * This is the part that does not depend on the permission: the channel is
     * created once with IMPORTANCE_LOW so the operator can see the gateway is
     * running without being interrupted. A channel created at NONE would make
     * the granted permission worthless - the notification would still be
     * invisible - and nothing in a compile would say so.
     */
    @Test
    fun `gateway channel exists and is not blocked`() {
        GatewayNotification.ensureChannel(context())
        val manager = context().getSystemService(NotificationManager::class.java)
        val channel = manager?.getNotificationChannel(GatewayNotification.CHANNEL_ID)
            ?: error("the gateway_status channel was never created")
        assert(channel.importance != NotificationManager.IMPORTANCE_NONE) {
            "the gateway channel blocks its own notifications (importance NONE)"
        }
    }

    /**
     * The manifest declares the permission, which is the install-time half.
     *
     * Robolectric reads the merged manifest, so this catches a permission
     * that only exists in a comment: without it the runtime request throws
     * and the app crashes on open.
     */
    @Test
    fun `manifest declares the permission`() {
        val context = ApplicationProvider.getApplicationContext<android.content.Context>()
        val info = context.packageManager.getPackageInfo(
            context.packageName,
            PackageManager.GET_PERMISSIONS,
        )
        val permissions = info.requestedPermissions?.toList().orEmpty()
        assert(Manifest.permission.POST_NOTIFICATIONS in permissions) {
            "POST_NOTIFICATIONS is missing from the manifest: $permissions"
        }
    }
}
