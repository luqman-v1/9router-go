package go.ninerouter.app

import android.content.Context
import android.content.SharedPreferences
import java.io.File

/**
 * The gateway's launch configuration, persisted across restarts.
 *
 * This is the app's own record of how the child process is started. The gateway
 * reads the same values from its environment, so the two must agree; the
 * property names here are the environment variable names the Go side reads
 * (`DATA_DIR`, `HOST`, `PORT`), not invented ones.
 *
 * Stored in SharedPreferences rather than a file the gateway reads directly:
 * the values are only consumed by [GatewayService] when it builds the child's
 * environment, and a settings file next to the binary would be a second source
 * of truth for something the app already owns.
 */
class GatewayConfig(context: Context) {
    private val prefs: SharedPreferences =
        context.getSharedPreferences("gateway_config", Context.MODE_PRIVATE)


    /**
     * The bind address. Loopback is the default and the safe one: the network
     * security config only permits cleartext to `127.0.0.1` and `localhost`, so
     * binding `0.0.0.0` without also opening that config would produce a
     * gateway the WebView cannot reach.
     */
    var host: String
        get() = prefs.getString(KEY_HOST, DEFAULT_HOST) ?: DEFAULT_HOST
        set(value) = prefs.edit().putString(KEY_HOST, value).apply()

    /**
     * The listen port. Kept as a string so an in-progress edit is not silently
     * coerced to 0 — [portOrDefault] is where the fallback is applied.
     */
    var port: String
        get() = prefs.getString(KEY_PORT, DEFAULT_PORT.toString()) ?: DEFAULT_PORT.toString()
        set(value) = prefs.edit().putString(KEY_PORT, value).apply()

    /** Whether the gateway should start automatically when the device boots. */
    var autoStart: Boolean
        get() = prefs.getBoolean(KEY_AUTO_START, false)
        set(value) = prefs.edit().putBoolean(KEY_AUTO_START, value).apply()

    /** Which tunnel daemon to run alongside the gateway, if any. */
    var tunnel: String
        get() = prefs.getString(KEY_TUNNEL, TUNNEL_NONE) ?: TUNNEL_NONE
        set(value) = prefs.edit().putString(KEY_TUNNEL, value).apply()

    /**
     * The port as an integer, falling back to [DEFAULT_PORT] for anything that
     * is not a usable number. A blank or malformed field must not crash the
     * service; the operator gets the default and can see it on the settings
     * screen.
     */
    fun portOrDefault(): Int {
        val parsed = port.trim().toIntOrNull() ?: return DEFAULT_PORT
        // Ports below 1024 need root, which an app never has, and the range
        // above 65535 is not a port. Both would fail at bind() with an error
        // that reads like a crash.
        return if (parsed in 1024..65535) parsed else DEFAULT_PORT
    }


    /**
     * The dashboard base URL implied by the current host and port.
     *
     * A wildcard bind (`0.0.0.0` or `::`) is not a destination: connecting to
     * it either fails or, on some stacks, resolves to an arbitrary local
     * address. The app always talks to its own gateway, so a wildcard is
     * rewritten to loopback here rather than at every call site — the address
     * shown to other devices still comes from [host] unchanged.
     */
    fun dashboardUrl(): String {
        val reachable = if (host == "0.0.0.0" || host == "::" || host.isEmpty()) {
            "127.0.0.1"
        } else {
            host
        }
        return "http://$reachable:${portOrDefault()}/"
    }

    /**
     * The address to open the dashboard from another device on this network.
     *
     * Blank when the gateway is bound to loopback only: it is not listening on
     * the LAN, so there is no such address and a row that says otherwise sends
     * the operator to a connection that cannot succeed. This is the one case
     * where the screen has to say nothing, and the tunnel rows below are what
     * covers it.
     *
     * A wildcard bind still needs the device's own address rather than the
     * `0.0.0.0` it was configured with, because connecting to a wildcard is not
     * a destination - the same reason [dashboardUrl] rewrites it, applied in the
     * other direction.
     */
    fun reachableFromNetwork(): String {
        val bind = host.trim()
        if (bind.isEmpty() || bind == "127.0.0.1" || bind == "localhost" || bind == "::1") return ""
        if (bind != "0.0.0.0" && bind != "::" && bind != "*") return "http://$bind:${portOrDefault()}/"
        val local = localAddress() ?: return ""
        return "http://$local:${portOrDefault()}/"
    }
    /** This device's address on its current network, or null if it has none. */
    private fun localAddress(): String? = try {
        val interfaces = java.util.Collections.list(java.net.NetworkInterface.getNetworkInterfaces())
        interfaces.asSequence()
            .filter { it.isUp && !it.isLoopback }
            .flatMap { java.util.Collections.list(it.getInetAddresses()).asSequence() }
            .firstOrNull { !it.isLoopbackAddress && it is java.net.Inet4Address }
            ?.hostAddress
    } catch (_: Exception) {
        null
    }
    fun reset(context: Context) {
        prefs.edit().clear().apply()
    }

    companion object {
        const val DEFAULT_HOST = "127.0.0.1"
        const val DEFAULT_PORT = 20130

        const val TUNNEL_NONE = "none"
        const val TUNNEL_CLOUDFLARE = "cloudflare"
        const val TUNNEL_TAILSCALE = "tailscale"

        private const val KEY_HOST = "host"
        private const val KEY_PORT = "port"
        private const val KEY_AUTO_START = "auto_start"
        private const val KEY_TUNNEL = "tunnel"
    }
}
