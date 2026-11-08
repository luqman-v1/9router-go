package go.ninerouter.app
import android.Manifest
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.PowerManager
import android.provider.Settings
/**
 * The two permissions the gateway cannot run without, asked for in the order
 * they matter.
 *
 * Both are runtime grants the platform only surfaces once, and both have an
 * OEM default that is worse than the platform's: on the device this was
 * written against, notifications were held at NONE until the app was asked,
 * and battery optimization suspended the child process while the service
 * still looked alive. Neither failure announces itself — the gateway keeps
 * its notification and its "running" state — so both are asked for
 * explicitly, with the consequence stated first, rather than left to the
 * operator to find in Settings.
 *
 * Kept apart from the activity that calls it because the decision logic
 * ("should I ask, or explain, or send to Settings") is the part worth
 * pinning, and a test that drives the whole activity to reach it asserts the
 * activity's lifecycle instead of the decision.
 */
class PermissionFlow(private val context: Context) {
    private val packageName: String = context.packageName

    /**
     * Whether the notification permission still needs asking.
     *
     * Below API 33 the permission is granted at install time, so the answer
     * is false everywhere: requesting it on an older device throws and takes
     * the open down with it.
     */
    fun needsNotificationPermission(): Boolean {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU) return false
        val granted = androidx.core.content.ContextCompat.checkSelfPermission(
            context,
            Manifest.permission.POST_NOTIFICATIONS,
        ) == android.content.pm.PackageManager.PERMISSION_GRANTED
        return !granted
    }

    /**
     * Whether the operator has already refused once and the platform will now
     * show a rationale.
     *
     * `shouldShowRequestPermissionRationale` is true exactly in that state:
     * false on a first ask (there is nothing to explain yet) and false again
     * after a permanent denial (the platform has stopped asking). So this is
     * what separates "explain, then ask" from "ask" and from "Settings only".
     */
    fun needsNotificationRationale(): Boolean {
        if (!needsNotificationPermission()) return false
        return context is android.app.Activity &&
            context.shouldShowRequestPermissionRationale(Manifest.permission.POST_NOTIFICATIONS)
    }

    /**
     * Whether the platform will no longer show the dialog at all.
     *
     * The state the "don't ask again" denial leaves behind: the permission is
     * unheld, the rationale flag is false, and only the app's Settings page
     * can change it. An app that keeps asking in this state shows a dialog
     * that immediately dismisses itself, which reads as a broken button.
     */
    fun notificationPermanentlyDenied(): Boolean {
        if (!needsNotificationPermission()) return false
        return context is android.app.Activity &&
            !context.shouldShowRequestPermissionRationale(Manifest.permission.POST_NOTIFICATIONS)
    }

    /** The app's own Settings page, where a permanently denied grant lives. */
    fun appSettingsIntent(): Intent =
        Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS).apply {
            data = Uri.fromParts("package", packageName, null)
        }

    /**
     * Whether the app is exempt from battery optimization, which is what the
     * gateway's survival after the screen goes off rests on.
     *
     * Read live rather than cached: the operator can revoke it from Settings
     * without opening the app, and a cached "exempt" would have the settings
     * row promising survival while the platform is killing the child.
     */
    fun isBatteryExempt(): Boolean =
        context.getSystemService(PowerManager::class.java)
            ?.isIgnoringBatteryOptimizations(packageName) == true

    /**
     * The system dialog that asks for the exemption for this app by name.
     *
     * `package:` rather than a bare scheme: the dialog is scoped to one app,
     * and a Uri without the scheme is rejected with an
     * ActivityNotFoundException on several OEM builds.
     */
    fun batteryExemptIntent(): Intent =
        Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS).apply {
            data = Uri.fromParts("package", packageName, null)
        }

    /** The app-details page, the always-allowed fallback when the dialog cannot show. */
    fun batterySettingsIntent(): Intent =
        Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS).apply {
            data = Uri.fromParts("package", packageName, null)
        }
}
