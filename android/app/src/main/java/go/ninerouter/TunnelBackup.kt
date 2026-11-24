package go.ninerouter.app

import org.json.JSONObject
import java.time.Instant

/**
 * The credentials and identity of one tunnel, exported so an operator can
 * move the whole public address from one device to another - the seller
 * case: this phone sells, the next one must answer on the same URL the
 * buyer was already using.
 *
 * One JSON document, one field per thing the gateway needs to start the
 * tunnel again: the mode, the mode's credential, the address it answers on,
 * and the safety switches the gateway's tunnel gate refuses to lift without.
 * Nothing else belongs here - the full data-directory backup carries the
 * rest, and this file is the small thing that travels in a chat.
 *
 * [build] takes the raw field values the screen is showing plus the
 * credentials the gateway reports; [parse] writes them back and tells the
 * caller which Cloudflare mode the tunnel was running in, because that is
 * the mode the import has to start in - starting a named tunnel as a quick
 * one would hand the buyer a different address and the whole point of the
 * import is gone.
 *
 * A plain [Map] rather than the screen's widgets on purpose: which values end
 * up in the document is a decision about a value, not a decision about a view,
 * so it can be exercised without a live form (see `TunnelBackupTest`).
 */
object TunnelBackup {
    /** The version written; a parse of an unknown version is a parse error, not a guess. */
    private const val VERSION = 1

    /** The kind marker that tells [parse] a document is one of ours. */
    const val KIND = "9router-tunnel"

    /** The identity of one tunnel, as [parse] reads it from a backup document. */
    data class Identity(
        val version: Int,
        val mode: String,
        val shortId: String = "",
        val workerUrl: String = "",
        val token: String = "",
        val customDomain: String = "",
        val cfApiToken: String = "",
        val cfZone: String = "",
        val cfAccountId: String = "",
        val requireLogin: Boolean = false,
        val requireApiKey: Boolean = false,
        val exportedAt: String = "",
    ) {
        /** A document with no recognizable version is not this app's to trust. */
        val knownVersion: Boolean get() = version == VERSION
    }

    /**
     * Builds the export document.
     *
     * [fields] is one entry per form box, keyed by the name the document
     * stores it under, in the raw text the operator sees (blanks included).
     * The form wins over the gateway for the boxes they share: the operator
     * has been editing, and an export that ignored what the operator sees
     * would export the address they are not about to start. A field only the
     * gateway knows - the zone name, the account id - is filled from
     * [status] when the form left it blank, because the form has no such box
     * and the restore needs it to provision into the same account.
     *
     * Blank values are dropped rather than written as empty strings, so the
     * document carries only what the tunnel actually has.
     */
    fun build(
        mode: String,
        fields: Map<String, String>,
        status: TunnelStatus,
        requireLogin: Boolean,
        requireApiKey: Boolean,
    ): JSONObject {
        val json = JSONObject().apply {
            put("version", VERSION)
            put("kind", KIND)
            put("mode", mode)
            for ((key, raw) in fields) {
                raw.trim().takeIf { it.isNotBlank() }?.let { put(key, it) }
            }
            status.cfZone.trim().takeIf { it.isNotBlank() }
                ?.let { zone -> if (!has("cfZone")) put("cfZone", zone) }
            status.cfAccountId.trim().takeIf { it.isNotBlank() }
                ?.let { id -> if (!has("cfAccountId")) put("cfAccountId", id) }
            put("requireLogin", requireLogin)
            put("requireApiKey", requireApiKey)
            put("exportedAt", Instant.now().toString())
        }
        return json
    }

    /**
     * Reads an import document.
     *
     * Returns `null` when the document is not a tunnel backup at all, so the
     * caller can say "that file is not a tunnel backup" instead of applying
     * the first field it happens to find. A present-but-wrong version still
     * parses, with [Identity.knownVersion] false: the caller gets the fields
     * to show what the file carries, and then refuses to apply what it does
     * not understand.
     */
    fun parse(text: String): Identity? {
        val json = try {
            JSONObject(text)
        } catch (_: Exception) {
            return null
        }
        if (json.optString("kind") != KIND) return null
        return Identity(
            version = json.optInt("version"),
            mode = json.optString("mode"),
            shortId = json.optString("shortId"),
            workerUrl = json.optString("workerUrl"),
            token = json.optString("token"),
            customDomain = json.optString("customDomain"),
            cfApiToken = json.optString("cfApiToken"),
            cfZone = json.optString("cfZone"),
            cfAccountId = json.optString("cfAccountId"),
            requireLogin = json.optBoolean("requireLogin"),
            requireApiKey = json.optBoolean("requireApiKey"),
            exportedAt = json.optString("exportedAt"),
        )
    }
}
