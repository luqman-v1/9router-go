package go.ninerouter.app

import android.content.Context

/**
 * The operator's Cloudflare Tunnel token, and nothing else.
 *
 * `cloudflared tunnel run --token` is a *named* tunnel: the connector is
 * registered in the operator's own Cloudflare account, and its hostnames are
 * whatever they configured there. That makes it the stable path — the address
 * a buyer is given is a hostname the operator owns, not a shortId mapped by
 * someone else's worker.
 *
 * The token is also what makes the tunnel work *at all* on Android. Go's
 * resolver reads `/etc/resolv.conf`, Android has none, and
 * `--dns-resolver-addrs` is only accepted by `tunnel run`. The quick-tunnel
 * subcommand rejects it, so a quick tunnel on this device cannot resolve
 * `api.trycloudflare.com` at all: it dies before printing a URL, with a
 * "connection refused" that reads like Cloudflare being down rather than a
 * missing nameserver.
 *
 * Stored in the app's private preferences. Not encrypted, and not claimed to
 * be: the token grants the ability to run the operator's connector and nothing
 * more, it cannot read or change the account, and the alternative was a
 * Keystore-backed store that was not taken. It is included in cloud backup
 * because the manifest sets `allowBackup="true"` — the same accepted cost the
 * dashboard password makes, for the same reason.
 */
class TunnelTokenConfig(context: Context) {

    private val prefs = context.applicationContext
        .getSharedPreferences("tunnel_token", Context.MODE_PRIVATE)

    var token: String
        get() = prefs.getString(KEY_TOKEN, "").orEmpty().trim()
        set(value) {
            prefs.edit().putString(KEY_TOKEN, value.trim()).apply()
        }

    /** True when the operator has a token, which is when the named path runs. */
    val hasToken: Boolean get() = token.isNotEmpty()

    /**
     * The hostname the operator configured, shown so a sale can name the
     * address rather than a shortId that only the worker understands.
     */
    var hostname: String
        get() = prefs.getString(KEY_HOSTNAME, "").orEmpty().trim()
        set(value) {
            prefs.edit().putString(KEY_HOSTNAME, value.trim()).apply()
        }

    companion object {
        private const val KEY_TOKEN = "token"
        private const val KEY_HOSTNAME = "hostname"
    }
}