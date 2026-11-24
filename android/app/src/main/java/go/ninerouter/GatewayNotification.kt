package go.ninerouter.app

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import androidx.core.app.NotificationCompat

/**
 * The persistent notification that keeps the foreground service alive.
 *
 * Android only lets a foreground service run while one is posted, and a
 * gateway that stops the moment the screen turns off is not a gateway. The
 * channel is created once with IMPORTANCE_LOW: the user should be able to
 * see that the gateway is running without being interrupted by it.
 */
object GatewayNotification {
    const val CHANNEL_ID = "gateway_status"
    const val NOTIFICATION_ID = 1001

    fun ensureChannel(context: Context) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return
        val manager = context.getSystemService(NotificationManager::class.java) ?: return
        if (manager.getNotificationChannel(CHANNEL_ID) != null) return

        val channel = NotificationChannel(
            CHANNEL_ID,
            context.getString(R.string.gateway_running),
            NotificationManager.IMPORTANCE_LOW,
        ).apply {
            description = "Shows whether the 9router gateway is running"
            setShowBadge(false)
        }
        manager.createNotificationChannel(channel)
    }

    /**
     * Builds the notification for the given state.
     *
     * [contentIntent] opens the dashboard; [stopIntent] stops the service;
     * [copyUrlIntent] opens the copy-URL menu.
     *
     * Exactly three actions, which is the count SystemUI renders. A fourth is
     * dropped silently, so the three addresses the operator copies cannot be
     * inline buttons here - see [CopyUrlActivity] for why they are a menu
     * instead.
     */
    fun build(
        context: Context,
        text: String,
        contentIntent: PendingIntent,
        stopIntent: PendingIntent,
        copyUrlIntent: PendingIntent = copyUrlIntent(context),
    ): Notification {
        ensureChannel(context)
        return NotificationCompat.Builder(context, CHANNEL_ID)
            .setContentTitle(context.getString(R.string.app_name))
            .setContentText(text)
            .setSmallIcon(android.R.drawable.stat_notify_sync)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setCategory(NotificationCompat.CATEGORY_SERVICE)
            .setForegroundServiceBehavior(NotificationCompat.FOREGROUND_SERVICE_IMMEDIATE)
            .setContentIntent(contentIntent)
            .addAction(0, context.getString(R.string.notif_copy_url), copyUrlIntent)
            .addAction(0, context.getString(R.string.stop), stopIntent)
            .build()
    }

    /** The type argument for ServiceCompat.startForeground, or 0 when unsupported. */
    fun foregroundType(): Int =
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC
        } else {
            0
        }

    fun contentIntent(context: Context): PendingIntent {
        val intent = Intent(context, AppHostActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
        }
        return PendingIntent.getActivity(
            context,
            0,
            intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
    }

    /**
     * The notification's Stop action.
     *
     * A fixed request code: there is one gateway, so there is one Stop button,
     * and no second PendingIntent can retarget this one.
     */
    fun stopIntent(context: Context): PendingIntent {
        val intent = Intent(context, GatewayService::class.java).apply {
            action = GatewayService.ACTION_STOP
        }
        return PendingIntent.getService(
            context,
            1,
            intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
    }
    /**
     * Opens the copy-URL menu.
     *
     * A distinct request code from [stopIntent]'s, because two
     * `PendingIntent`s that differ only in their extras are the *same*
     * intent as far as the system is concerned: the equality is on the
     * component, action and request code, so reusing one code would leave
     * the second call returning the first intent and the "Copy URL" action
     * stopping the gateway.
     */
    fun copyUrlIntent(context: Context): PendingIntent {
        val intent = CopyUrlActivity.intent(context)
        return PendingIntent.getActivity(
            context,
            2,
            intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
    }
}
