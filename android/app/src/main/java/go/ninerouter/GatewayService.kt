package go.ninerouter.app

import android.app.NotificationManager
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Binder
import android.os.IBinder

import androidx.core.app.ServiceCompat
import java.io.File
import java.io.IOException
import java.util.concurrent.CompletableFuture
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong

/**
 * Owns the gateway child process.
 *
 * The gateway is a stock arm64 build of the same Go binary that runs on the
 * server, launched as a child of this service with stdin closed. That last
 * detail matters: [go.ninerouter.app]'s entry point checks whether stdin is a
 * terminal and shows an interactive menu when it is, and a child whose stdin
 * is a pipe reads EOF on that menu and boots the server instead. Closing
 * stdin is what makes the Android launch behave like the service-unit launch.
 *
 * Lifecycle: the process is started once and left running. It is stopped only
 * by [ACTION_STOP] or by onDestroy, both of which send SIGTERM first so the
 * Go server can drain its SQLite writes and in-flight SSE streams, and only
 * then force-kill the leftovers.
 */
class GatewayService : Service() {
    companion object {
        const val ACTION_STOP = "go.ninerouter.app.action.STOP"
        const val ACTION_START = "go.ninerouter.app.action.START"
        const val ACTION_RESTART = "go.ninerouter.app.action.RESTART"

        const val DEFAULT_PORT = 20130
        private const val HOST = "127.0.0.1"

        /** Set once the gateway has answered on its listener. */
        val isRunning = AtomicBoolean(false)

        /**
         * When the gateway was last started, in `elapsedRealtime` terms.
         *
         * Written by the service at the moment [isRunning] turns true, and
         * zeroed when it turns false, because the service owns the gateway's
         * lifecycle and a screen that measures it locally would restart its own
         * count on every configuration change - an operator who rotated the
         * phone would watch a two-hour gateway report "Up 3s".
         *
         * `elapsedRealtime` rather than `currentTimeMillis`: it is monotonic,
         * so a clock adjustment or a timezone change cannot make the uptime go
         * backwards, and it is already the right basis for a duration.
         */
        val startedAt = AtomicLong(0L)
        /**
         * The live child process, for the host screen's telemetry read.
         *
         * Written by the instance at start and cleared at stop. It is a
         * `@Volatile` reference rather than the instance's own field because
         * the telemetry section is constructed by a fragment that has no
         * handle on the service, and the read it makes is two small `/proc`
         * files keyed by this process's pid.
         */
        @Volatile
        var processRef: Process? = null

        fun start(context: Context) {
            val intent = Intent(context, GatewayService::class.java).apply {
                action = ACTION_START
            }
            context.startForegroundService(intent)
        }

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
         * Asks the service to stop the current child and start a fresh one.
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
    }

    private val binder = LocalBinder()
    private var process: Process? = null
    private var logFile: File? = null
    private lateinit var config: GatewayConfig
    private val dataDirStore by lazy { DataDirStore(this) }

    inner class LocalBinder : Binder() {
        fun service(): GatewayService = this@GatewayService
    }

    override fun onBind(intent: Intent): IBinder = binder

    override fun onCreate() {
        super.onCreate()
        config = GatewayConfig(this)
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

    private fun startGateway() {
        if (process?.isAlive == true) {
            updateNotification(getString(R.string.gateway_running))
            return
        }

        val binary: File
        try {
            binary = GatewayBinary.resolve(this)
        } catch (e: Exception) {
            fail(getString(R.string.gateway_failed), e)
            return
        }

        // The data directory comes from the store, not from filesDir directly:
        // the operator may have picked a folder, and the gateway must be started
        // against the one they are looking at. It falls back to the app-private
        // default when nothing is saved, which is the location that survives an
        // app update without a backup agent.
        val dataDir = dataDirStore.effectiveDir(this)
        val log = File(filesDir, "gateway.log")
        logFile = log

        // The CLI token is derived from two files the gateway itself writes, and
        // the only writer today is daemon.Stop — a path this app does not use.
        // Without them, GatewayStop would derive an empty token and every stop
        // would fall back to destroy(). Creating them here means the stop path
        // is authenticated from the very first launch.
        ensureTokenFiles(dataDir)

        val builder = ProcessBuilder(
            binary.absolutePath,
            // No arguments: the bare invocation with a non-terminal stdin is
            // the supported headless path.
        ).directory(dataDir)
            .redirectErrorStream(true)
            .redirectOutput(ProcessBuilder.Redirect.appendTo(log))

        // Environment. HTTP_PROXY/HTTPS_PROXY are deliberately left unset: a
        // proxy set for the shell is not necessarily reachable from this app's
        // network namespace, and a dead proxy turns every upstream call into a
        // connection error that looks like a provider outage.
        val env = builder.environment()
        env["DATA_DIR"] = dataDir.absolutePath
        env["HOST"] = config.host
        env["PORT"] = config.portOrDefault().toString()
        env["LOG_FILE"] = log.absolutePath
        // The APK bundles cloudflared as `libcloudflared.so` beside the
        // gateway binary in the same nativeLibraryDir. The gateway looks for
        // it in NATIVE_LIB_DIR first, then in a scan of /data/app — but that
        // scan is a fallback for a caller that does not know its own layout,
        // and it costs a directory walk on every tunnel enable. Passing the
        // directory the app already knows is both faster and exact: without
        // it, a gateway whose scan failed would download its own copy from
        // GitHub on a device whose Go resolver cannot reach a nameserver.
        env["NATIVE_LIB_DIR"] = applicationInfo.nativeLibraryDir
        // The gateway's Go runtime has no /etc/resolv.conf on Android, so
        // without an explicit nameserver it dials [::1]:53 and every outbound
        // call — provider request, catalog sync, tunnel enable — fails as a
        // connection refusal. The framework knows the real servers; the
        // gateway cannot ask. An empty value leaves the stdlib default in
        // place rather than pointing it at something wrong.
        activeDnsServers(this).takeIf { it.isNotEmpty() }?.let { env["DNS_SERVERS"] = it }
        // The vault warning at boot is noise on a phone; the master key is
        // either configured or the credentials are stored in the private DB.
        env["ROUTER_MASTER_KEY"] = ""

        try {
            val started = builder.start()
            process = started
            processRef = started
            // A child whose stdin is the inherited pipe would read EOF on the
            // menu; closing it is what makes the bare invocation boot the
            // server. See the class doc.
            started.outputStream.close()

            Thread {
                try {
                    val code = started.waitFor()
                    isRunning.set(false)
                    startedAt.set(0L)
                    updateNotification(getString(R.string.gateway_stopped))
                    AppLog.w("GatewayService", "gateway exited with code $code")
                } catch (_: InterruptedException) {
                    Thread.currentThread().interrupt()
                }
            }.apply {
                name = "gateway-waiter"
                isDaemon = true
                start()
            }

            // The flag is what SettingsFragment reads to decide whether the
            // gateway is up, and it used to be written on the stop paths only:
            // a gateway that had started and was serving fine still reported
            // "Stopped" until it exited, so Run looked broken and the Restart
            // and Stop buttons stayed disabled.
            isRunning.set(true)
            startedAt.set(android.os.SystemClock.elapsedRealtime())
            updateNotification(getString(R.string.gateway_running))

        } catch (e: IOException) {
            fail(getString(R.string.gateway_failed), e)
        }
    }

    private fun stopGateway() {
        val current = process
        if (current == null || !current.isAlive) {
            isRunning.set(false)
            startedAt.set(0L)
            stopSelf()
            return
        }

        // The shutdown request is an HTTP call, and a service's onDestroy and
        // its action handler both run on the main thread, where Android throws
        // NetworkOnMainThreadException instead of letting the call through.
        // The exception was caught and logged as a failed stop, so every stop
        // fell back to destroy() and cut a SQLite write mid-transaction —
        // exactly what the portable path exists to avoid. Do the network work
        // on a worker and wait here, so callers keep their synchronous
        // ordering without a network call on the main thread.
        // The same data-dir resolution the start path uses: a different
        // directory would carry a token derived from a machine id the running
        // process never had, and every stop would fail auth.
        val acknowledged = try {
            CompletableFuture
                .supplyAsync {
                    GatewayStop.request(
                        dataDirStore.effectiveDir(this),
                        config.host,
                        config.portOrDefault(),
                    )
                }
                .get(8, TimeUnit.SECONDS)
        } catch (e: Exception) {
            AppLog.w("GatewayService", "stop request did not complete", e)
            false
        }

        try {
            // Bounded wait. A stream stuck mid-drain must not hold the app open.
            if (!current.waitFor(10, TimeUnit.SECONDS)) {
                current.destroy()
                current.waitFor(2, TimeUnit.SECONDS)
            }
        } catch (_: InterruptedException) {
            Thread.currentThread().interrupt()
            current.destroy()
        }

        if (!acknowledged) {
            AppLog.w("GatewayService", "gateway did not acknowledge the stop request; process destroyed")
        }
        // The tunnel outlives its purpose the moment the gateway is gone: a
        // published URL pointing at a closed port is worse than no URL.

        isRunning.set(false)
        startedAt.set(0L)
        process = null
        processRef = null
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
        isRunning.set(false)
        startedAt.set(0L)
        updateNotification(message)
        AppLog.e("GatewayService", message, cause)
    }

    override fun onDestroy() {
        stopGateway()
        super.onDestroy()
    }

    override fun onTaskRemoved(rootIntent: Intent?) {
        // The user swiped the app away. The gateway keeps running: that is the
        // point of a foreground service, and a proxy that dies with the task
        // list is not useful.
        super.onTaskRemoved(rootIntent)
    }
}
