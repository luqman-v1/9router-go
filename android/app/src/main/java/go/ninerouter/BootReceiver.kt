package go.ninerouter.app
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
/**
 * Starts the gateway when the device finishes booting, if the operator asked
 * for that.
 *
 * The receiver is what makes "run without ever opening the app" possible at
 * all: a foreground service cannot be started from a broadcast that is not
 * delivered to a component, and BOOT_COMPLETED is delivered only to a
 * manifest-registered receiver. This is the whole reason the file exists.
 *
 * Two behaviours worth naming:
 *
 * - The setting is read here rather than cached anywhere. A boot receiver runs
 *   in the app's process whether or not an activity was ever opened, so the
 *   SharedPreferences it reads are the real ones - the same file the Settings
 *   switch writes.
 * - Android only delivers BOOT_COMPLETED to an app that has been launched at
 *   least once since the install. An app installed and never opened gets no
 *   broadcast and starts no gateway, which is the platform's behaviour rather
 *   than something this can work around. The Settings switch is the record of
 *   the operator's intent, and it is honoured from the first boot after the
 *   app has been opened.
 *
 * Other actions are ignored: LOCKED_BOOT_COMPLETED arrives on some devices
 * before the user is unlocked, and starting a foreground service from a
 * direct-boot context is refused. The plain BOOT_COMPLETED is the one that
 * means "the device is usable".
 */
class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action != Intent.ACTION_BOOT_COMPLETED) return

        // One gateway, one switch. The default is false because a boot-time
        // start is a foreground service appearing on someone who did not ask
        // for it; the Settings row says so and turns it on deliberately.
        if (!GatewayConfig(context).startOnBoot) return
        AppLog.i("BootReceiver", "boot: starting the gateway")
        GatewayService.start(context)
    }
}
