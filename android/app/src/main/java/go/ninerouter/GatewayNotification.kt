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
     * [contentIntent] opens the dashboard; [stopIntent] stops the service.
     * Both are explicit so a stale broadcast cannot restart the gateway.
     */
    fun build(context: Context, text: String, contentIntent: PendingIntent, stopIntent: PendingIntent): Notification {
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
        val intent = Intent(context, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
        }
        return PendingIntent.getActivity(
            context,
            0,
            intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
    }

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
}
