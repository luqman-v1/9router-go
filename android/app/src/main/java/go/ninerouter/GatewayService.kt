package go.ninerouter.app

import android.app.NotificationManager
import android.app.Service
import android.content.Context
import android.content.Intent
import android.os.Binder
import android.os.IBinder

import androidx.core.app.ServiceCompat
import java.io.File
import java.io.IOException
import java.util.concurrent.CompletableFuture
import java.util.concurrent.TimeUnit

/**
 * Owns the gateway child process.
 *
 * The gateway is a stock arm64 build of the same Go binary that runs on the
 * server, launched as a child of this service with stdin closed. That last
 * detail matters: the binary checks whether stdin is a terminal and shows an
 * interactive menu when it is, and a child whose stdin is a pipe reads EOF on
 * that menu and boots the server instead. Closing stdin is what makes the
 * Android launch behave like the service-unit launch.
 *
 * One gateway runs on this device — the operator's own. Its files live in the
 * data directory [GatewayLaunch] resolves, and a change to the port, the bind
 * address or that directory takes effect on the next [restart].
 *
 * Lifecycle: the process is started once and left running. It is stopped only
 * by [ACTION_STOP] or by onDestroy, both of which ask the gateway to shut down
 * first so it can drain its SQLite writes and in-flight SSE streams, and only
 * then force-kill what is left.
 */
class GatewayService : Service() {
    companion object {
        const val ACTION_STOP = "go.ninerouter.app.action.STOP"
        const val ACTION_START = "go.ninerouter.app.action.START"
        const val ACTION_RESTART = "go.ninerouter.app.action.RESTART"

        /**
         * Starts the gateway.
         *
         * The service is a foreground service, so it has to be started through
         * `startForegroundService` to get the five-second window it posts its
         * notification in.
         */
        fun start(context: Context) {
            val intent = Intent(context, GatewayService::class.java).apply {
                action = ACTION_START
            }
            context.startForegroundService(intent)
        }

        /** Stops the gateway. A no-op when the service is already gone. */
        fun stop(context: Context) {
            val intent = Intent(context, GatewayService::class.java).apply {
                action = ACTION_STOP
            }
            try {
                context.startService(intent)
            } catch (_: IllegalStateException) {
                // The service is already gone; nothing to stop.
            }
        }

        /**
         * Replaces the child for a configuration change.
         *
         * A restart is the only way to apply a changed port, host or data
         * directory: those values are read when the child's environment is
         * built, so an edit to them does nothing until the process is replaced.
         */
        fun restart(context: Context) {
            val intent = Intent(context, GatewayService::class.java).apply {
                action = ACTION_RESTART
            }
            context.startService(intent)
        }

        /** True when the gateway has a live child process. */
        fun isRunning(): Boolean = InstanceRegistry.isRunning

        /** The gateway's launch time, or 0 when it is not running. */
        fun startedAt(): Long = InstanceRegistry.startedAt
    }

    private val binder = LocalBinder()

    inner class LocalBinder : Binder() {
        fun service(): GatewayService = this@GatewayService
    }

    override fun onBind(intent: Intent): IBinder = binder

    override fun onCreate() {
        super.onCreate()
        GatewayNotification.ensureChannel(this)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        // The notification has to be posted within five seconds of
        // startForegroundService, or the system kills the process. It is posted
        // before the child is launched so a slow extraction cannot cost the
        // app its life.
        val notification = GatewayNotification.build(
            this,
            getString(R.string.gateway_starting),
            GatewayNotification.contentIntent(this),
            GatewayNotification.stopIntent(this),
        )
        ServiceCompat.startForeground(
            this,
            GatewayNotification.NOTIFICATION_ID,
            notification,
            GatewayNotification.foregroundType(),
        )

        when (intent?.action) {
            ACTION_STOP -> {
                stopGateway()
                return START_NOT_STICKY
            }
            ACTION_RESTART -> {
                restartGateway()
                return START_STICKY
            }
            else -> startGateway()
        }
        return START_STICKY
    }

    /**
     * Stops the current child and starts a new one with the configuration as it
     * stands now.
     *
     * The stop is the graceful one — the shutdown endpoint, then `destroy()` as
     * the fallback — so a restart does not cut a SQLite write that a plain stop
     * would have drained. The new child is started on the same call stack, which
     * is why this is safe to call from the UI thread: the wait is bounded by
     * [stopGateway]'s own deadline.
     */
    private fun restartGateway() {
        stopGateway()
        startGateway()
    }

    /**
     * Starts the gateway, if it is not already running.
     *
     * The working directory, `DATA_DIR`, `HOST` and `PORT` come from
     * [GatewayLaunch], so the child's files and its listener are the ones the
     * Settings screen shows.
     */
    private fun startGateway() {
        if (InstanceRegistry.isRunning) {
            updateNotification(getString(R.string.gateway_running))
            return
        }

        val dataDir = GatewayLaunch.dataDir(this)
        val log = GatewayLaunch.logFile(this)
        val binary = GatewayBinary.resolve(this)
        if (!dataDir.isDirectory) dataDir.mkdirs()

        // The CLI token is derived from two files the gateway itself writes, and
        // the only writer today is daemon.Stop — a path this app does not use.
        // Without them, the stop would derive an empty token and every stop
        // would fall back to destroy(). Creating them on every launch means the
        // stop path is authenticated from the very first start.
        ensureTokenFiles(dataDir)

        val builder = ProcessBuilder(
            binary.absolutePath,
            // No arguments: the bare invocation with a non-terminal stdin is
            // the supported headless path.
        ).directory(dataDir)
            .redirectErrorStream(true)
            .redirectOutput(ProcessBuilder.Redirect.appendTo(log))

        builder.environment().apply {
            putAll(GatewayLaunch.env(this@GatewayService))
            // LOG_FILE is redundant with redirectOutput here, but the gateway
            // reads it for the paths it opens itself.
            put("LOG_FILE", log.absolutePath)
        }

        try {
            val started = startProcess(binary, builder)
            InstanceRegistry.put(started)
            // A child whose stdin were the inherited pipe would read EOF on the
            // menu; closing it is what makes the bare invocation boot the
            // server. See the class doc.
            started.outputStream.close()

            Thread {
                try {
                    val code = started.waitFor()
                    InstanceRegistry.remove()
                    updateNotification(getString(R.string.gateway_stopped))
                    AppLog.w("GatewayService", "gateway exited with code $code")
                    stopSelf()
                } catch (_: InterruptedException) {
                    Thread.currentThread().interrupt()
                }
            }.apply {
                name = "gateway-waiter"
                isDaemon = true
                start()
            }

            updateNotification(getString(R.string.gateway_running))
        } catch (e: IOException) {
            fail(getString(R.string.gateway_failed), e)
        }
    }

    /**
     * Starts the gateway, falling back to the bundled binary when the writable
     * one cannot be executed.
     *
     * The fallback exists because the failure is not detectable before the
     * attempt: whether `exec()` of a file under `filesDir` is permitted is a
     * property of the SELinux domain the whole app runs in, not of the file's
     * mode, so `canExecute()` returns true on a binary that then fails with
     * `EACCES` ("error=13"). Targeting API 28 keeps the permissive domain (see
     * `build.gradle`), but a device that refuses anyway would otherwise leave an
     * in-place gateway update as a permanently broken install: the updated copy
     * is what [GatewayBinary.resolve] prefers, and nothing else would ever start.
     *
     * The stale copy is deleted rather than left in place, so the next resolve
     * does not return it again, and so an operator who reads the log sees one
     * warning instead of one per start.
     */
    private fun startProcess(binary: File, builder: ProcessBuilder): Process {
        try {
            return builder.start()
        } catch (e: IOException) {
            val bundled = runCatching { GatewayBinary.bundled(this) }.getOrNull() ?: throw e
            if (binary.absolutePath == bundled.absolutePath) throw e
            AppLog.w(
                "GatewayService",
                "updated gateway cannot be executed (${e.message}); falling back to the bundled one",
            )
            binary.delete()
            // The recorded version described the file just deleted, so the
            // update check must compare against the bundled version again.
            GatewayBinaryUpdater(this).forgetInstalledVersion()
            builder.command().let { command ->
                command[0] = bundled.absolutePath
            }
            return builder.start()
        }
    }

    /**
     * Stops the gateway.
     *
     * The shutdown request runs off the main thread: a service's onDestroy and
     * its action handler both run there, where Android throws
     * NetworkOnMainThreadException instead of letting an HTTP call through.
     * Caught and logged as a failed stop, that exception made every stop fall
     * back to destroy() and cut a SQLite write mid-transaction.
     */
    private fun stopGateway() {
        val current = InstanceRegistry.process
        if (current == null) {
            stopSelf()
            return
        }

        val port = GatewayConfig(this).portOrDefault()

        val acknowledged = try {
            CompletableFuture
                .supplyAsync {
                    GatewayStop.request(GatewayLaunch.dataDir(this), GatewayConfig(this).host, port)
                }
                .get(8, TimeUnit.SECONDS)
        } catch (e: Exception) {
            AppLog.w("GatewayService", "stop request did not complete", e)
            false
        }

        try {
            if (!current.waitFor(10, TimeUnit.SECONDS)) {
                current.destroy()
                current.waitFor(2, TimeUnit.SECONDS)
            }
        } catch (_: InterruptedException) {
            Thread.currentThread().interrupt()
            current.destroy()
        }

        if (!acknowledged) {
            AppLog.w("GatewayService", "gateway did not acknowledge the stop; process destroyed")
        }

        InstanceRegistry.remove()
        stopForeground(STOP_FOREGROUND_REMOVE)
        stopSelf()
    }

    /**
     * Creates the two hex files the gateway derives its CLI token from, if they
     * are absent.
     *
     * The gateway reads them but writes them only on a path this app does not
     * use (`daemon.Stop`), so an Android launch would leave them missing and
     * [GatewayStop] would derive an empty token — turning every stop into an
     * unauthenticated request that the server answers with 401.
     *
     * The bytes are 16 and 32 hex characters respectively, matching what the Go
     * side generates with `readOrCreateHexFile`; the derivation only ever
     * concatenates them, so any hex of the right shape works. SecureRandom is
     * the same source the Go side uses.
     */
    private fun ensureTokenFiles(dataDir: File) {
        try {
            val machineId = File(dataDir, "machine-id")
            if (!machineId.isFile) {
                machineId.writeText(randomHex(16))
            }
            val authDir = File(dataDir, "auth").apply { mkdirs() }
            val secret = File(authDir, "cli-secret")
            if (!secret.isFile) {
                secret.writeText(randomHex(32))
            }
        } catch (e: Exception) {
            // Not fatal: the gateway still runs, and a stop that cannot
            // authenticate falls back to destroying the process.
            AppLog.w("GatewayService", "could not create token files", e)
        }
    }

    private fun randomHex(bytes: Int): String {
        val buf = ByteArray(bytes)
        java.security.SecureRandom().nextBytes(buf)
        return buf.joinToString("") { "%02x".format(it) }
    }

    /** Replaces the single foreground notification's text. */
    private fun updateNotification(text: String) {
        val notification = GatewayNotification.build(
            this,
            text,
            GatewayNotification.contentIntent(this),
            GatewayNotification.stopIntent(this),
        )
        val manager = getSystemService(NotificationManager::class.java)
        manager?.notify(GatewayNotification.NOTIFICATION_ID, notification)
    }

    private fun fail(message: String, cause: Exception) {
        InstanceRegistry.remove()
        AppLog.e("GatewayService", message, cause)
        updateNotification(message)
        stopForeground(STOP_FOREGROUND_REMOVE)
        stopSelf()
    }

    override fun onDestroy() {
        // A foreground service dying while its gateway keeps running leaves a
        // process nothing can reach, which is a leak that outlives the app.
        if (InstanceRegistry.isRunning) stopGateway()
        super.onDestroy()
    }

    override fun onTaskRemoved(rootIntent: Intent?) {
        // The user swiped the app away. The gateway keeps running: that is the
        // point of a foreground service, and a proxy that dies with the task
        // list is not useful.
        super.onTaskRemoved(rootIntent)
    }
}
