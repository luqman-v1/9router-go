package go.ninerouter.app

import android.content.Context
import java.io.File

/**
 * Where the gateway's files live, and everything needed to start it.
 *
 * One gateway runs on this device: the operator's own. There is no registry of
 * instances and no port allocation to arbitrate, so the values that used to be
 * read from a per-instance record are read from the same two sources the
 * Settings screen writes — [GatewayConfig] for the bind address, the port and
 * the autostart switches, and [DataDirStore] for the data directory.
 */
object GatewayLaunch {
    /** The directory the gateway runs in: its SQLite file, log and token files. */
    fun dataDir(context: Context): File =
        DataDirStore(context.applicationContext).effectiveDir(context.applicationContext)

    /** The log the child's stdout and stderr are appended to. */
    fun logFile(context: Context): File = File(dataDir(context), "gateway.log")

    /** The address this device dials the gateway on, wildcard binds mapped to loopback. */
    fun baseUrl(context: Context): String = GatewayConfig(context).dashboardUrl()

    /**
     * The child's environment.
     *
     * `DATA_DIR`, `HOST` and `PORT` are the three that place the gateway: it
     * resolves its pid file, its log and its SQLite path from `DATA_DIR`, and
     * listens on `PORT`.
     */
    fun env(context: Context): Map<String, String> {
        val app = context.applicationContext
        val dataDir = dataDir(app)
        val config = GatewayConfig(app)
        val env = mutableMapOf(
            "DATA_DIR" to dataDir.absolutePath,
            "HOST" to config.host,
            "PORT" to config.portOrDefault().toString(),
        )
        // The gateway has no /etc/resolv.conf on Android, so without an explicit
        // nameserver it dials [::1]:53 and every outbound call fails as a
        // connection refusal. The framework knows the real servers; the gateway
        // cannot ask.
        activeDnsServers(app).takeIf { it.isNotEmpty() }?.let { env["DNS_SERVERS"] = it }
        // The vault warning at boot is noise on a phone; the master key is
        // either configured or the credentials are stored in the private DB.
        env["ROUTER_MASTER_KEY"] = ""
        // The APK bundles cloudflared beside the gateway in nativeLibraryDir.
        env["NATIVE_LIB_DIR"] = app.applicationInfo.nativeLibraryDir
        // A fresh database receives this credential. The gateway's own fallback
        // is upstream's published one, which the dashboard refuses for remote
        // access.
        env["INITIAL_PASSWORD"] = GatewayDefaults.INITIAL_PASSWORD
        return env
    }
}
