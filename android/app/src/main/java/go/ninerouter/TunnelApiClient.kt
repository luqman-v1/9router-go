package go.ninerouter.app

import android.content.Context
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import org.json.JSONObject

/**
 * The gateway's tunnel API, spoken from the app's own screen.
 *
 * This exists so the Tunnels screen and the dashboard cannot disagree. The
 * gateway owns the tunnel - it spawns cloudflared, it holds the state file, it
 * probes the process - so the screen reads and writes that state rather than
 * keeping a second copy of it. The previous screen kept a local
 * [TunnelStore] of profile *choices* and a [TunnelDaemon] the app drove
 * itself, which meant the dashboard could show a running tunnel while the app
 * showed a disabled one, and neither was wrong about its own world.
 *
 * Three Cloudflare modes, one route. `POST /api/tunnel/enable` takes an empty
 * body for a quick tunnel, a `token` for a named one, and a `cfApiToken` for
 * auto-provisioning - see [enable]. The mode is inferred from which field is
 * filled, which is why the request is built field by field rather than sent as
 * a fixed shape.
 *
 * Tailscale is a second connector with its own routes: [tailscaleEnable] logs
 * the gateway's node in and starts Funnel, and [tailscaleDisable] stops it
 * without touching cloudflared. The two run at the same time, so neither
 * request reaches the other's route.
 *
 * Every call is one of three outcomes. [Result.Ok] carries the server's own
 * text when it has any, because the gateway's reason for a refusal ("login is
 * required before exposing the gateway") is the reason the operator needs.
 */
class TunnelApiClient(context: Context) {
    private val api = ApiClient(context)

    /** What a tunnel call came back with. */
    sealed class Result {
        /** The server accepted it. [message] is the server's own words, if any. */
        data class Ok(val message: String) : Result()
        /** The server refused, with a reason the operator has to act on. */
        data class Refused(val message: String) : Result()
        /**
         * The CLI token is no longer accepted.
         *
         * Mapped from [ApiClient.Result.Unauthorized] rather than folded into
         * [Refused]: a 401 on a native call is not the gateway refusing an
         * operation, it is this app's credential having gone stale, and the
         * only thing that fixes it is re-pointing the gateway at the DATA_DIR
         * the app is using.
         */
        data class Unauthorized(val message: String) : Result()
        /** The gateway could not be reached at all. */
        data class Unreachable(val reason: String) : Result()
        /**
         * The gateway answered, and the answer is "not yet, do this first".
         *
         * A 200 whose body says `success: false` - Tailscale reporting that
         * the node needs a browser login, or that Funnel is not switched on in
         * the admin console. Folding it into [Ok] would show a success toast
         * over a tunnel that is not running; folding it into [Refused] would
         * colour it as an error when it is a step. [actionUrl] is what the
         * operator has to open, when there is one.
         */
        data class NeedsAction(val message: String, val actionUrl: String) : Result()
    }

    /**
     * Starts a tunnel.
     *
     * An empty [token] means quick tunnel, which is the default and the only
     * mode that needs nothing from Cloudflare: cloudflared gets a random
     * `*.trycloudflare.com` hostname and the gateway is reachable on it within
     * seconds. A non-empty [token] switches to a named tunnel the operator
     * already made in the Cloudflare dashboard, and a non-empty [cfApiToken]
     * switches to auto-provisioning, where the gateway creates the tunnel, the
     * ingress rule and the DNS record from that token - no Cloudflare
     * dashboard step left.
     *
     * [cfApiToken] wins when both are set: it creates the tunnel a connector
     * token would otherwise name, so honouring the connector token would ask
     * for a tunnel that is about to be made anyway.
     */
    suspend fun enable(
        token: String = "",
        shortId: String = "",
        customDomain: String = "",
        cfApiToken: String = "",
        cfAccountId: String = "",
        cfZone: String = "",
        workerUrl: String = "",
    ): Result = call(
        path = "api/tunnel/enable",
        body = JSONObject().apply {
            if (shortId.isNotBlank()) put("shortId", shortId)
            if (token.isNotBlank()) put("token", token)
            if (customDomain.isNotBlank()) put("customDomain", customDomain)
            if (cfApiToken.isNotBlank()) put("cfApiToken", cfApiToken)
            if (cfAccountId.isNotBlank()) put("cfAccountId", cfAccountId)
            if (cfZone.isNotBlank()) put("cfZone", cfZone)
            if (workerUrl.isNotBlank()) put("tunnelWorkerUrl", workerUrl)
        },
    )

    /** Stops the tunnel. */
    suspend fun disable(): Result = call("api/tunnel/disable", JSONObject())
    /**
     * Asks the gateway whether it can reach a Tailscale install.
     *
     * Separate from [status] because the answer is about the gateway's host,
     * not about this screen: the `tailscale` binary runs on the machine the
     * gateway runs on, so "installed" is a fact about that host. A phone
     * cannot install it, which is why the answer has to reach the operator
     * here rather than be assumed.
     */
    suspend fun tailscaleCheck(): Result = call("api/tunnel/tailscale-check", JSONObject())
    /**
     * Same question as [tailscaleCheck], with the gateway's own answer kept.
     *
     * The screen needs the fields, not the sentence: `installed` is what says
     * whether pressing Enable can work at all, and `loggedIn` is what says
     * whether the answer is a login link or an auth key. [Result.Ok] flattens
     * the body to a message, so this reads the JSON underneath instead of
     * guessing at a string that already means one of three things.
     *
     * A null result is "the gateway did not answer", which is the same state a
     * screen that never called this is in, and draws the same thing: nothing.
     */
    suspend fun tailscaleProbe(): JSONObject? =
        when (val r = api.get("api/tunnel/tailscale-check")) {
            is ApiClient.Result.Ok -> r.body
            else -> null
        }
    /**
     * Starts the gateway's Tailscale Funnel, or reports what is in the way.
     *
     * An [authKey] authenticates the node headlessly; without one the gateway
     * answers `needsLogin` with the URL the operator has to open, and that URL
     * is the reason this is a separate call from a plain enable.
     */
    suspend fun tailscaleEnable(authKey: String = ""): Result = call(
        path = "api/tunnel/tailscale-enable",
        body = JSONObject().apply {
            if (authKey.isNotBlank()) put("authKey", authKey)
        },
    )
    /** Stops the Funnel without logging the node out. */
    suspend fun tailscaleDisable(): Result = call("api/tunnel/tailscale-disable", JSONObject())

    /**
     * Rewrites the ingress rule to point at this gateway's own origin.
     *
     * Separate from [enable] because an operator who moved the gateway to a
     * new port needs the rule fixed without tearing the tunnel down: a
     * disable/enable would give back a different URL and break whatever
     * client is already pointed at the old one.
     */
    suspend fun repairOrigin(): Result = call("api/tunnel/repair-origin", JSONObject())

    /**
     * Reads the live tunnel state.
     *
     * The gateway probes the process rather than trusting a stored flag, so a
     * connector that died comes back as not running - which is the whole
     * reason this is an API call and not a settings read.
     */
    suspend fun status(): TunnelStatus = withContext(Dispatchers.IO) {
        when (val r = api.get("api/tunnel/status")) {
            is ApiClient.Result.Ok -> TunnelStatus.from(r.body)
            is ApiClient.Result.Unauthorized -> TunnelStatus(
                error = "The gateway no longer accepts this device's token. " +
                    "Check that the gateway is using the data directory this app is.",
            )
            is ApiClient.Result.Refused -> TunnelStatus(
                error = r.message.ifBlank { "HTTP ${r.code}" },
            )
            is ApiClient.Result.Unreachable -> TunnelStatus(error = r.reason)
        }
    }

    private suspend fun call(path: String, body: JSONObject): Result =
        when (val r = api.post(path, body)) {
            is ApiClient.Result.Ok -> {
                // The gateway answers some refusals with a 200 and a
                // `success: false` body - Tailscale's login and
                // Funnel-not-enabled paths. Reading the flag is what keeps a
                // "Started" toast from appearing over a tunnel that is not up.
                val payload = r.body
                if (payload.has("success") && !payload.optBoolean("success")) {
                    Result.NeedsAction(
                        payload.optString("message").ifBlank {
                            payload.optString("error").ifBlank { "The gateway needs one more step." }
                        },
                        payload.optString("authUrl").ifBlank {
                            payload.optString("enableUrl")
                        },
                    )
                } else {
                    Result.Ok(
                        payload.optString("message").ifBlank {
                            payload.optString("tunnelUrl").ifBlank { "OK" }
                        },
                    )
                }
            }
            is ApiClient.Result.Refused -> Result.Refused(
                r.message.ifBlank { "Refused (HTTP ${r.code})" },
            )
            is ApiClient.Result.Unauthorized -> Result.Unauthorized(
                "The gateway no longer accepts this device's token.",
            )
            is ApiClient.Result.Unreachable -> Result.Unreachable(r.reason)
        }
}

/**
 * The tunnel state as the gateway reports it.
 *
 * Every field defaults to the empty state so a partial response - an older
 * gateway that does not yet know about [cfApiToken], say - still parses into a
 * usable object instead of throwing halfway through.
 */
data class TunnelStatus(
    val enabled: Boolean = false,
    val running: Boolean = false,
    val mode: String = "",
    val tunnelUrl: String = "",
    val publicUrl: String = "",
    val shortId: String = "",
    val customDomain: String = "",
    val workerUrl: String = "",
    val token: String = "",
    val cfApiToken: String = "",
    /** The address this tunnel served before its latest rotation, if any. */
    val previousUrl: String = "",
    val rotatedAt: String = "",
    /** The gateway's Funnel is switched on and serving. */
    val tailscaleEnabled: Boolean = false,
    val tailscaleRunning: Boolean = false,
    /** The node has an authenticated Tailscale session, with or without a funnel. */
    val tailscaleLoggedIn: Boolean = false,
    val tailscaleUrl: String = "",
    val tailscaleAuthKey: String = "",
    val error: String = "",
) {
    /** The address to show the operator: public if there is one, else the tunnel URL. */
    val address: String get() = publicUrl.ifBlank { tunnelUrl }
    /** True when a connector is up and answering. */
    val live: Boolean get() = enabled && running && error.isBlank()
    /** True when the gateway's Tailscale funnel is up and answering. */
    val tailscaleLive: Boolean get() = tailscaleEnabled && tailscaleRunning && error.isBlank()

    /**
     * The gateway's own reason, reworded for the one refusal an operator can
     * actually do something about.
     *
     * The dashboard gates these routes behind a session, so a gateway nobody
     * has logged into yet answers 401 with a JSON error body. Showing that raw
     * body ("HTTP 401: {error: invalid_api_key...}") reads as a broken app
     * rather than as the gateway saying "log in first", which is the whole
     * reason the operator cannot start a tunnel from here. Any other refusal is
     * the gateway's own words, because it knows why it said no.
     */
    val friendlyError: String
        get() {
            val raw = error
            if (raw.isBlank()) return ""
            if (raw.contains("401") || raw.contains("session required")) {
                return "The gateway needs a dashboard login before it will start a tunnel. " +
                    "Open the dashboard once and sign in, then come back."
            }
            if (raw.contains("connect") || raw.contains("timed out")) {
                return "The gateway did not answer in time. It may still be starting."
            }
            return raw
        }

    companion object {
        /**
         * Reads the nested status response.
         *
         * The gateway answers with two objects, `tunnel` and `tailscale`, not
         * one flat map: they are two independent connectors that happen to be
         * reachable through one route. Reading only the top level would parse
         * a perfectly good response as all-empty, which is how a screen comes
         * to say "off" over a running tunnel.
         */
        fun from(json: JSONObject): TunnelStatus {
            val tunnel = json.optJSONObject("tunnel") ?: JSONObject()
            val tailscale = json.optJSONObject("tailscale") ?: JSONObject()
            return TunnelStatus(
                enabled = tunnel.optBoolean("enabled"),
                running = tunnel.optBoolean("running"),
                mode = tunnel.optString("mode"),
                tunnelUrl = tunnel.optString("tunnelUrl"),
                publicUrl = tunnel.optString("publicUrl"),
                shortId = tunnel.optString("shortId"),
                customDomain = tunnel.optString("customDomain"),
                workerUrl = tunnel.optString("workerUrl"),
                previousUrl = tunnel.optString("previousUrl"),
                rotatedAt = tunnel.optString("rotatedAt"),
                token = tunnel.optString("token"),
                cfApiToken = tunnel.optString("cfApiToken"),
                tailscaleEnabled = tailscale.optBoolean("enabled"),
                tailscaleRunning = tailscale.optBoolean("running"),
                tailscaleLoggedIn = tailscale.optBoolean("loggedIn"),
                tailscaleUrl = tailscale.optString("tunnelUrl"),
                tailscaleAuthKey = tailscale.optString("authKey"),
            )
        }
    }
}
