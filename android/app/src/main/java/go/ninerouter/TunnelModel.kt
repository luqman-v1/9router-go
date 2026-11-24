package go.ninerouter.app

import android.content.Context
import org.json.JSONObject
import java.io.File
import java.security.SecureRandom

/**
 * One gateway's public identity.
 *
 * A quick Cloudflare tunnel gives a *rotating* `*.trycloudflare.com` hostname
 * that changes on every reconnect. That is useless to sell: a buyer who wrote
 * down last week's address finds a dead URL with nothing to tell them why.
 *
 * So the address a buyer is given is not the tunnel's own hostname. It is
 * `https://r<shortId>.abc-tunnel.us`, where `shortId` is minted once and kept,
 * and the `abc-tunnel.us` worker maps that shortId onto whatever tunnel URL is
 * currently live. The hostname a buyer holds is stable; what it points at is
 * refreshed behind it.
 *
 * Exactly the contract the upstream gateway's `internal/tunnel` package
 * implements — same shortId alphabet, same `r` prefix on the public URL, same
 * `<DATA_DIR>/tunnel/state.json` layout — so a tunnel the gateway itself
 * started is one this app can adopt and keep selling, rather than two tunnels
 * with two identities for one gateway.
 */
data class TunnelModel(
    /** The DNS label. Minted once, reused forever: it is the identity. */
    val shortId: String,
    /** The tunnel's own current hostname, `https://<x>.trycloudflare.com`. */
    val tunnelUrl: String = "",
    /** The stable address handed to a buyer. */
    val publicUrl: String = publicUrlFor(shortId),
    /** When [tunnelUrl] last replaced a different one. */
    val rotatedAt: Long = 0L,
) {
    companion object {
        /**
         * The mapping service that turns a shortId into a live tunnel URL.
         *
         * The same value the gateway binary uses, so a shortId registered by
         * either side resolves identically.
         */
        const val WORKER_BASE_URL = "https://abc-tunnel.us"

        /**
         * The characters a shortId is drawn from.
         *
         * The four that read ambiguously when someone retypes a URL from a
         * chat message — 0/O, 1/l/I — are omitted, because a mistyped address
         * is a support ticket, and a buyer retyping an address is the normal
         * case.
         */
        private const val SHORT_ID_CHARS = "abcdefghijklmnpqrstuvwxyz23456789"

        private const val SHORT_ID_LEN = 6

        /** The stable public URL for [shortId]. */
        fun publicUrlFor(shortId: String): String =
            if (shortId.isEmpty()) "" else "https://r$shortId.${workerHost(WORKER_BASE_URL)}"

        /**
         * The bare host of a mapping service URL.
         *
         * `WORKER_BASE_URL` is a full origin (`https://abc-tunnel.us`), and the
         * public address is `r<id>` *added as a subdomain* of it. Concatenating
         * the two produced `https://rajajahttps://abc-tunnel.us/` — a URL with
         * the scheme inside the hostname, which resolves nowhere and which no
         * test caught because the address was never compared against the shape
         * the Go side serves. This is the one place that scheme is stripped.
         */
        internal fun workerHost(workerUrl: String): String {
            val raw = workerUrl.trim().ifEmpty { WORKER_BASE_URL }
            val withScheme = if (raw.contains("://")) raw else "https://$raw"
            val host = withScheme
                .replace(Regex("^[a-zA-Z][a-zA-Z0-9+.-]*://"), "")
                .trimEnd('/')
                .substringBefore('/')
            return host.ifEmpty { "abc-tunnel.us" }
        }

        /**
         * Mints a random identifier.
         *
         * [SecureRandom] rather than `math/rand`, because a guessable shortId
         * is a guessable public URL to someone else's gateway: the label is not
         * a secret, but it is the only thing standing between a buyer's
         * database and anyone who can count.
         */
        fun generateShortId(): String {
            val random = SecureRandom()
            return buildString(SHORT_ID_LEN) {
                while (length < SHORT_ID_LEN) {
                    append(SHORT_ID_CHARS[random.nextInt(SHORT_ID_CHARS.length)])
                }
            }
        }

        /**
         * Normalises a typed id into the bare form the worker routes.
         *
         * The `r` is drawn on the dashboard in front of the field, so an
         * operator who types one anyway — `rajaja` — would be stored with it
         * and served `rrajaja.abc-tunnel.us`, an address the worker does not
         * route. Only a *single* leading `r` followed by enough characters is
         * trimmed: `router` and `redfox` are real identities that happen to
         * start with r, and renaming them to `outer`/`edfox` would silently
         * point a buyer at a different tunnel.
         */
        fun resolveShortId(custom: String): String {
            var trimmed = custom.lowercase().trim()
            while (trimmed.length > 3 && trimmed.startsWith("r")) {
                trimmed = trimmed.substring(1)
            }
            return if (isValid(trimmed)) trimmed else generateShortId()
        }

        /** True when [id] is usable as a DNS label and as a Cloudflare tunnel name. */
        fun isValid(id: String): Boolean {
            if (id.length < 3 || id.length > 20) return false
            if (id.startsWith("-") || id.endsWith("-")) return false
            return id.all { it in 'a'..'z' || it in '0'..'9' || it == '-' }
        }
    }
}

/** The one place a shortId, a base URL and a tunnel URL are read. */
class TunnelModelConfig(context: Context) {

    private val app: Context = context.applicationContext

    /**
     * The identity the gateway already has, if the gateway itself started one.
     *
     * Read from the gateway's own `tunnel/state.json` before minting a new one:
     * a device whose operator has been running the stock gateway already holds
     * a shortId that a buyer may have been given, and minting a second one
     * would silently invalidate it.
     */
    fun inheritedShortId(dataDir: String): String? = tunnel(dataDir)?.shortId

    /**
     * The tunnel identity for this gateway, or null when it has none yet.
     *
     * `state.json` is the gateway's own file and is where `shortId` lives: that
     * is the field both the gateway and this app must agree on, and the gateway
     * is the process that actually owns the tunnel. `app-state.json` holds only
     * the tunnel URL the app last saw, because a URL is not an identity — it
     * rotates, and writing the rotating half into the identity file would make
     * a stale URL look like a different tunnel.
     */
    fun tunnel(dataDir: String): TunnelModel? {
        val file = File(File(dataDir, "tunnel"), "state.json")
        if (!file.isFile) return null
        return runCatching {
            val o = JSONObject(file.readText())
            TunnelModel(
                shortId = o.optString("shortId"),
                tunnelUrl = o.optString("tunnelUrl"),
                rotatedAt = o.optLong("rotatedAt", 0L),
            ).takeIf { it.shortId.isNotEmpty() && TunnelModel.isValid(it.shortId) }
        }.getOrNull()
    }

    /**
     * Records the identity the app owns, so a restart reuses it.
     *
     * Written to `state.json` — the gateway's own file — rather than a private
     * one, because the shortId is the thing the gateway and the app must agree
     * on: two files holding a shortId each is two identities, and one of them
     * belongs to a buyer. `tunnelUrl` is written beside it so the row can show
     * the live address without a tunnel process around, and it is the field a
     * rotation overwrites rather than appends to.
     */
    fun save(dataDir: String, model: TunnelModel) {
        val dir = File(File(dataDir, "tunnel").absolutePath)
        if (!dir.isDirectory) dir.mkdirs()
        val file = File(dir, "state.json")
        val body = JSONObject().apply {
            put("shortId", model.shortId)
            put("tunnelUrl", model.tunnelUrl)
            put("rotatedAt", model.rotatedAt)
        }
        // Atomic, the same shape every other store in this app writes: a
        // half-written identity is a buyer holding an address that no longer
        // resolves, and the temp-then-rename is what makes that impossible.
        val tmp = File(dir, "app-state.tmp")
        tmp.writeText(body.toString())
        if (!tmp.renameTo(file)) {
            tmp.copyTo(file, overwrite = true)
            tmp.delete()
        }
    }
}