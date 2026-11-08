package go.ninerouter.app

import org.json.JSONArray
import org.json.JSONObject

/**
 * The dashboard's settings, as the native Settings screen sees them.
 *
 * One object, one wire shape: `GET /api/settings` returns this and `PUT
 * /api/settings` accepts it, so the native screen edits the same fields the
 * dashboard edits. The dashboard remains the source of truth — a native edit is
 * a read-modify-write against whatever the dashboard last wrote, never a merge
 * against a native-side cache.
 *
 * Two kinds of field live here, and they are read differently:
 *
 * - **Writable fields** are read back from `GET /api/settings` and written with
 *   `PUT /api/settings`. [build] carries the ones present in a payload, so a
 *   field the operator has never set is absent rather than zero — which matters
 *   because a `false` sent as a value would overwrite a `true` the dashboard
 *   set under a name the native screen does not render.
 * - **Secret fields** (`password`, `oidcClientSecret`) are stripped from the
 *   GET response: the server keeps them and answers with a derived
 *   `hasPassword` instead. They are write-only, so they are set through
 *   [changes] as a plain value and never appear in [build].
 *
 * The protected keys (`password` written directly, `mitmSudoEncrypted`) are
 * rejected by the server with 400. [protectedKeys] names them so the UI can
 * refuse a write before it spends a round trip, but it is a courtesy: the
 * server's check is the one that is authoritative.
 */
data class DashboardSettings(
    // --- Token savers -------------------------------------------------
    val rtkEnabled: Boolean? = null,
    val rtkMode: String? = null,
    val rtkIntensity: String? = null,
    val rtkMaxLines: Int? = null,
    val rtkMaxChars: Int? = null,
    val rtkDeduplicate: Boolean? = null,
    val rtkCategories: JSONObject? = null,
    val rtkFilters: JSONObject? = null,
    val rtkRawRetention: String? = null,
    val cavemanEnabled: Boolean? = null,
    val cavemanMode: String? = null,
    val cavemanLevel: String? = null,
    val cavemanAutoClarity: Boolean? = null,
    val cavemanLanguage: String? = null,
    val cavemanInputMode: Boolean? = null,
    val cavemanPreserveKeywords: String? = null,
    val ponytailEnabled: Boolean? = null,
    val ponytailLevel: String? = null,
    val adhdEnabled: Boolean? = null,
    val adhdLevel: String? = null,
    val headroomEnabled: Boolean? = null,
    val headroomUrl: String? = null,
    val headroomTimeoutMs: Int? = null,
    val headroomKompress: Boolean? = null,
    val headroomCodeAware: Boolean? = null,
    val semanticCacheEnabled: Boolean? = null,
    val semanticCacheTTL: Int? = null,
    val semanticCacheMaxEntries: Int? = null,
    // --- Security and auth --------------------------------------------
    val requireLogin: Boolean? = null,
    val requireApiKey: Boolean? = null,
    val authMode: String? = null,
    val ssoType: String? = null,
    val oidcIssuerUrl: String? = null,
    val oidcClientId: String? = null,
    val oidcScopes: String? = null,
    val oidcLoginLabel: String? = null,
    val samlEntryPoint: String? = null,
    val samlIssuer: String? = null,
    val samlCert: String? = null,
    val samlLoginLabel: String? = null,
    val samlAttributeEmail: String? = null,
    val samlAttributeName: String? = null,
    val sessionTimeout: String? = null,
    val hasPassword: Boolean? = null,
    // --- Routing -------------------------------------------------------
    val fallbackStrategy: String? = null,
    val comboStrategy: String? = null,
    val stickyRoundRobinLimit: Int? = null,
    val comboStickyRoundRobinLimit: Int? = null,
    val forceFallback: Boolean? = null,
    val enableObservability: Boolean? = null,
    val observabilityMode: String? = null,
    // --- Data and observability ----------------------------------------
    val retentionDays: Int? = null,
    val maxRequestRecords: Int? = null,
    val usageHistoryRetentionDays: Int? = null,
    // --- System prompt -------------------------------------------------
    val systemPromptEnabled: Boolean? = null,
    val systemPromptPrefix: String? = null,
    val systemPromptSuffix: String? = null,
    // --- Network and tunnel --------------------------------------------
    val tunnelDashboardAccess: Boolean? = null,
    val tunnelWatchdogEnabled: Boolean? = null,
    val tailscaleWatchdogEnabled: Boolean? = null,
    val hideUnusedTunnel: Boolean? = null,
    val tunnelWorkerUrl: String? = null,
    val outboundProxyEnabled: Boolean? = null,
    val outboundProxyUrl: String? = null,
    val outboundNoProxy: String? = null,
    // --- Branding ------------------------------------------------------
    val appName: String? = null,
    val appLogoUrl: String? = null,
    // --- Layout --------------------------------------------------------
    val navVisibility: JSONObject? = null,
    val displayCurrency: JSONObject? = null,
    // --- Display -------------------------------------------------------
    /**
     * Whether the dashboard's heavy Settings blocks start unfolded: the
     * currency rate grid, the per-panel Usage list, the sidebar
     * feature-visibility row. A server setting now, so the native Display
     * switch and the dashboard's own switch read and write one value instead
     * of a browser `localStorage` copy that was lost on a new device.
     */
    val advancedSettingsVisible: Boolean? = null,
    // --- Updates -------------------------------------------------------
    val autoUpdate: Boolean? = null
) {
    companion object {
        /** Endpoint both directions use, so there is one place to change it. */
        const val PATH = "api/settings"

        /**
         * Keys the server refuses with 400. `password` is written through the
         * change-password flow (`currentPassword` + `newPassword`) instead, and
         * `mitmSudoEncrypted` is managed by the gateway itself.
         */
        val protectedKeys = setOf("password", "mitmSudoEncrypted")

        /** Keys the GET response never carries, because they hold secrets. */
        val secretKeys = setOf("password", "oidcClientSecret")

        /**
         * Every field [build] may emit, in the order the dashboard groups them.
         *
         * This is the contract the native screen is checked against: a key
         * absent here is a field the screen cannot write, which is what keeps a
         * native-only name from reaching the settings row.
         */
        val writableKeys: List<String> = listOf(
            "rtkEnabled", "rtkMode", "rtkIntensity", "rtkMaxLines", "rtkMaxChars",
            "rtkDeduplicate", "rtkCategories", "rtkFilters", "rtkRawRetention",
            "cavemanEnabled", "cavemanMode", "cavemanLevel", "cavemanAutoClarity",
            "cavemanLanguage", "cavemanInputMode", "cavemanPreserveKeywords",
            "ponytailEnabled", "ponytailLevel", "adhdEnabled", "adhdLevel",
            "headroomEnabled", "headroomUrl", "headroomTimeoutMs", "headroomKompress",
            "headroomCodeAware", "semanticCacheEnabled", "semanticCacheTTL",
            "semanticCacheMaxEntries",
            "requireLogin", "requireApiKey", "authMode", "ssoType",
            "oidcIssuerUrl", "oidcClientId", "oidcScopes", "oidcLoginLabel",
            "samlEntryPoint", "samlIssuer", "samlCert", "samlLoginLabel",
            "samlAttributeEmail", "samlAttributeName", "sessionTimeout",
            "fallbackStrategy", "comboStrategy", "stickyRoundRobinLimit",
            "comboStickyRoundRobinLimit", "forceFallback", "enableObservability",
            "observabilityMode",
            "retentionDays", "maxRequestRecords", "usageHistoryRetentionDays",
            "systemPromptEnabled", "systemPromptPrefix", "systemPromptSuffix",
            "tunnelDashboardAccess", "tunnelWatchdogEnabled",
            "tailscaleWatchdogEnabled", "hideUnusedTunnel", "tunnelWorkerUrl",
            "outboundProxyEnabled", "outboundProxyUrl", "outboundNoProxy",
            "appName", "appLogoUrl",
            "navVisibility", "displayCurrency", "advancedSettingsVisible", "autoUpdate"
        )

        /** Numeric keys, so the UI can validate before the round trip. */
        val numericKeys: Set<String> = setOf(
            "rtkMaxLines", "rtkMaxChars", "headroomTimeoutMs",
            "semanticCacheTTL", "semanticCacheMaxEntries",
            "stickyRoundRobinLimit", "comboStickyRoundRobinLimit",
            "retentionDays", "maxRequestRecords", "usageHistoryRetentionDays"
        )

        /**
         * Reads a `GET /api/settings` body.
         *
         * A field the payload omits stays `null`, which the UI renders as
         * "unset" rather than as `false` or `0`. Sending a default instead
         * would make an untouched setting look configured, and the next write
         * would persist that default over whatever the dashboard stored.
         */
        fun parse(body: JSONObject): DashboardSettings {
            fun bool(k: String) = if (body.has(k) && !body.isNull(k)) body.optBoolean(k) else null
            fun int(k: String) = if (body.has(k) && !body.isNull(k)) body.optInt(k) else null
            fun str(k: String) = if (body.has(k) && !body.isNull(k)) body.optString(k) else null
            fun obj(k: String) = if (body.has(k) && !body.isNull(k)) body.optJSONObject(k) else null
            return DashboardSettings(
                rtkEnabled = bool("rtkEnabled"),
                rtkMode = str("rtkMode"),
                rtkIntensity = str("rtkIntensity"),
                rtkMaxLines = int("rtkMaxLines"),
                rtkMaxChars = int("rtkMaxChars"),
                rtkDeduplicate = bool("rtkDeduplicate"),
                rtkCategories = obj("rtkCategories"),
                rtkFilters = obj("rtkFilters"),
                rtkRawRetention = str("rtkRawRetention"),
                cavemanEnabled = bool("cavemanEnabled"),
                cavemanMode = str("cavemanMode"),
                cavemanLevel = str("cavemanLevel"),
                cavemanAutoClarity = bool("cavemanAutoClarity"),
                cavemanLanguage = str("cavemanLanguage"),
                cavemanInputMode = bool("cavemanInputMode"),
                cavemanPreserveKeywords = str("cavemanPreserveKeywords"),
                ponytailEnabled = bool("ponytailEnabled"),
                ponytailLevel = str("ponytailLevel"),
                adhdEnabled = bool("adhdEnabled"),
                adhdLevel = str("adhdLevel"),
                headroomEnabled = bool("headroomEnabled"),
                headroomUrl = str("headroomUrl"),
                headroomTimeoutMs = int("headroomTimeoutMs"),
                headroomKompress = bool("headroomKompress"),
                headroomCodeAware = bool("headroomCodeAware"),
                semanticCacheEnabled = bool("semanticCacheEnabled"),
                semanticCacheTTL = int("semanticCacheTTL"),
                semanticCacheMaxEntries = int("semanticCacheMaxEntries"),
                requireLogin = bool("requireLogin"),
                requireApiKey = bool("requireApiKey"),
                authMode = str("authMode"),
                ssoType = str("ssoType"),
                oidcIssuerUrl = str("oidcIssuerUrl"),
                oidcClientId = str("oidcClientId"),
                oidcScopes = str("oidcScopes"),
                oidcLoginLabel = str("oidcLoginLabel"),
                samlEntryPoint = str("samlEntryPoint"),
                samlIssuer = str("samlIssuer"),
                samlCert = str("samlCert"),
                samlLoginLabel = str("samlLoginLabel"),
                samlAttributeEmail = str("samlAttributeEmail"),
                samlAttributeName = str("samlAttributeName"),
                sessionTimeout = str("sessionTimeout"),
                hasPassword = bool("hasPassword"),
                fallbackStrategy = str("fallbackStrategy"),
                comboStrategy = str("comboStrategy"),
                stickyRoundRobinLimit = int("stickyRoundRobinLimit"),
                comboStickyRoundRobinLimit = int("comboStickyRoundRobinLimit"),
                forceFallback = bool("forceFallback"),
                enableObservability = bool("enableObservability"),
                observabilityMode = str("observabilityMode"),
                retentionDays = int("retentionDays"),
                maxRequestRecords = int("maxRequestRecords"),
                usageHistoryRetentionDays = int("usageHistoryRetentionDays"),
                systemPromptEnabled = bool("systemPromptEnabled"),
                systemPromptPrefix = str("systemPromptPrefix"),
                systemPromptSuffix = str("systemPromptSuffix"),
                tunnelDashboardAccess = bool("tunnelDashboardAccess"),
                tunnelWatchdogEnabled = bool("tunnelWatchdogEnabled"),
                tailscaleWatchdogEnabled = bool("tailscaleWatchdogEnabled"),
                hideUnusedTunnel = bool("hideUnusedTunnel"),
                tunnelWorkerUrl = str("tunnelWorkerUrl"),
                outboundProxyEnabled = bool("outboundProxyEnabled"),
                outboundProxyUrl = str("outboundProxyUrl"),
                outboundNoProxy = str("outboundNoProxy"),
                appName = str("appName"),
                appLogoUrl = str("appLogoUrl"),
                navVisibility = obj("navVisibility"),
                displayCurrency = obj("displayCurrency"),
                advancedSettingsVisible = bool("advancedSettingsVisible"),
                autoUpdate = bool("autoUpdate")
            )
        }
    }

    /**
     * The PUT body for [changes], written against the dashboard's own shape.
     *
     * Only non-null fields are emitted, so an untouched field is absent rather
     * than a zero value — `PUT /api/settings` merges the body into the stored
     * row, and an explicit `false` would overwrite a `true` set elsewhere.
     *
     * Secret values are passed through [changes] rather than set here: they
     * never round-trip through `GET`, so a settings object cannot carry one.
     */
    fun changes(): Map<String, Any?> = buildMap {
        writableKeys.forEach { key ->
            val v = valueOf(key)
            if (v != null) put(key, v)
        }
    }

    /**
     * Returns one field's value as a JSON-ready value, or `null` when unset.
     *
     * The dispatch is by name rather than by reflection: the dashboard's field
     * names are its contract, and a reflection-based copy would silently emit a
     * renamed Kotlin property under the old wire name.
     */
    fun valueOf(key: String): Any? = when (key) {
        "rtkEnabled" -> rtkEnabled
        "rtkMode" -> rtkMode
        "rtkIntensity" -> rtkIntensity
        "rtkMaxLines" -> rtkMaxLines
        "rtkMaxChars" -> rtkMaxChars
        "rtkDeduplicate" -> rtkDeduplicate
        "rtkCategories" -> rtkCategories
        "rtkFilters" -> rtkFilters
        "rtkRawRetention" -> rtkRawRetention
        "cavemanEnabled" -> cavemanEnabled
        "cavemanMode" -> cavemanMode
        "cavemanLevel" -> cavemanLevel
        "cavemanAutoClarity" -> cavemanAutoClarity
        "cavemanLanguage" -> cavemanLanguage
        "cavemanInputMode" -> cavemanInputMode
        "cavemanPreserveKeywords" -> cavemanPreserveKeywords
        "ponytailEnabled" -> ponytailEnabled
        "ponytailLevel" -> ponytailLevel
        "adhdEnabled" -> adhdEnabled
        "adhdLevel" -> adhdLevel
        "headroomEnabled" -> headroomEnabled
        "headroomUrl" -> headroomUrl
        "headroomTimeoutMs" -> headroomTimeoutMs
        "headroomKompress" -> headroomKompress
        "headroomCodeAware" -> headroomCodeAware
        "semanticCacheEnabled" -> semanticCacheEnabled
        "semanticCacheTTL" -> semanticCacheTTL
        "semanticCacheMaxEntries" -> semanticCacheMaxEntries
        "requireLogin" -> requireLogin
        "requireApiKey" -> requireApiKey
        "authMode" -> authMode
        "ssoType" -> ssoType
        "oidcIssuerUrl" -> oidcIssuerUrl
        "oidcClientId" -> oidcClientId
        "oidcScopes" -> oidcScopes
        "oidcLoginLabel" -> oidcLoginLabel
        "samlEntryPoint" -> samlEntryPoint
        "samlIssuer" -> samlIssuer
        "samlCert" -> samlCert
        "samlLoginLabel" -> samlLoginLabel
        "samlAttributeEmail" -> samlAttributeEmail
        "samlAttributeName" -> samlAttributeName
        "sessionTimeout" -> sessionTimeout
        "fallbackStrategy" -> fallbackStrategy
        "comboStrategy" -> comboStrategy
        "stickyRoundRobinLimit" -> stickyRoundRobinLimit
        "comboStickyRoundRobinLimit" -> comboStickyRoundRobinLimit
        "forceFallback" -> forceFallback
        "enableObservability" -> enableObservability
        "observabilityMode" -> observabilityMode
        "retentionDays" -> retentionDays
        "maxRequestRecords" -> maxRequestRecords
        "usageHistoryRetentionDays" -> usageHistoryRetentionDays
        "systemPromptEnabled" -> systemPromptEnabled
        "systemPromptPrefix" -> systemPromptPrefix
        "systemPromptSuffix" -> systemPromptSuffix
        "tunnelDashboardAccess" -> tunnelDashboardAccess
        "tunnelWatchdogEnabled" -> tunnelWatchdogEnabled
        "tailscaleWatchdogEnabled" -> tailscaleWatchdogEnabled
        "hideUnusedTunnel" -> hideUnusedTunnel
        "tunnelWorkerUrl" -> tunnelWorkerUrl
        "outboundProxyEnabled" -> outboundProxyEnabled
        "outboundProxyUrl" -> outboundProxyUrl
        "outboundNoProxy" -> outboundNoProxy
        "appName" -> appName
        "appLogoUrl" -> appLogoUrl
        "navVisibility" -> navVisibility
        "displayCurrency" -> displayCurrency
        "autoUpdate" -> autoUpdate
        // Not a writable field: the server strips it from GET and refuses it on
        // write. Reading it back is how a caller notices a mistake, not a
        // supported way to carry it.
        else -> null
    }

    /** Copies [key] to [value], leaving every other field untouched. */
    fun with(key: String, value: Any?): DashboardSettings = when (key) {
        "rtkEnabled" -> copy(rtkEnabled = value as? Boolean)
        "rtkMode" -> copy(rtkMode = value as? String)
        "rtkIntensity" -> copy(rtkIntensity = value as? String)
        "rtkMaxLines" -> copy(rtkMaxLines = value as? Int)
        "rtkMaxChars" -> copy(rtkMaxChars = value as? Int)
        "rtkDeduplicate" -> copy(rtkDeduplicate = value as? Boolean)
        "rtkCategories" -> copy(rtkCategories = value as? JSONObject)
        "rtkFilters" -> copy(rtkFilters = value as? JSONObject)
        "rtkRawRetention" -> copy(rtkRawRetention = value as? String)
        "cavemanEnabled" -> copy(cavemanEnabled = value as? Boolean)
        "cavemanMode" -> copy(cavemanMode = value as? String)
        "cavemanLevel" -> copy(cavemanLevel = value as? String)
        "cavemanAutoClarity" -> copy(cavemanAutoClarity = value as? Boolean)
        "cavemanLanguage" -> copy(cavemanLanguage = value as? String)
        "cavemanInputMode" -> copy(cavemanInputMode = value as? Boolean)
        "cavemanPreserveKeywords" -> copy(cavemanPreserveKeywords = value as? String)
        "ponytailEnabled" -> copy(ponytailEnabled = value as? Boolean)
        "ponytailLevel" -> copy(ponytailLevel = value as? String)
        "adhdEnabled" -> copy(adhdEnabled = value as? Boolean)
        "adhdLevel" -> copy(adhdLevel = value as? String)
        "headroomEnabled" -> copy(headroomEnabled = value as? Boolean)
        "headroomUrl" -> copy(headroomUrl = value as? String)
        "headroomTimeoutMs" -> copy(headroomTimeoutMs = value as? Int)
        "headroomKompress" -> copy(headroomKompress = value as? Boolean)
        "headroomCodeAware" -> copy(headroomCodeAware = value as? Boolean)
        "semanticCacheEnabled" -> copy(semanticCacheEnabled = value as? Boolean)
        "semanticCacheTTL" -> copy(semanticCacheTTL = value as? Int)
        "semanticCacheMaxEntries" -> copy(semanticCacheMaxEntries = value as? Int)
        "requireLogin" -> copy(requireLogin = value as? Boolean)
        "requireApiKey" -> copy(requireApiKey = value as? Boolean)
        "authMode" -> copy(authMode = value as? String)
        "ssoType" -> copy(ssoType = value as? String)
        "oidcIssuerUrl" -> copy(oidcIssuerUrl = value as? String)
        "oidcClientId" -> copy(oidcClientId = value as? String)
        "oidcScopes" -> copy(oidcScopes = value as? String)
        "oidcLoginLabel" -> copy(oidcLoginLabel = value as? String)
        "samlEntryPoint" -> copy(samlEntryPoint = value as? String)
        "samlIssuer" -> copy(samlIssuer = value as? String)
        "samlCert" -> copy(samlCert = value as? String)
        "samlLoginLabel" -> copy(samlLoginLabel = value as? String)
        "samlAttributeEmail" -> copy(samlAttributeEmail = value as? String)
        "samlAttributeName" -> copy(samlAttributeName = value as? String)
        "sessionTimeout" -> copy(sessionTimeout = value as? String)
        "fallbackStrategy" -> copy(fallbackStrategy = value as? String)
        "comboStrategy" -> copy(comboStrategy = value as? String)
        "stickyRoundRobinLimit" -> copy(stickyRoundRobinLimit = value as? Int)
        "comboStickyRoundRobinLimit" -> copy(comboStickyRoundRobinLimit = value as? Int)
        "forceFallback" -> copy(forceFallback = value as? Boolean)
        "enableObservability" -> copy(enableObservability = value as? Boolean)
        "observabilityMode" -> copy(observabilityMode = value as? String)
        "retentionDays" -> copy(retentionDays = value as? Int)
        "maxRequestRecords" -> copy(maxRequestRecords = value as? Int)
        "usageHistoryRetentionDays" -> copy(usageHistoryRetentionDays = value as? Int)
        "systemPromptEnabled" -> copy(systemPromptEnabled = value as? Boolean)
        "systemPromptPrefix" -> copy(systemPromptPrefix = value as? String)
        "systemPromptSuffix" -> copy(systemPromptSuffix = value as? String)
        "tunnelDashboardAccess" -> copy(tunnelDashboardAccess = value as? Boolean)
        "tunnelWatchdogEnabled" -> copy(tunnelWatchdogEnabled = value as? Boolean)
        "tailscaleWatchdogEnabled" -> copy(tailscaleWatchdogEnabled = value as? Boolean)
        "hideUnusedTunnel" -> copy(hideUnusedTunnel = value as? Boolean)
        "tunnelWorkerUrl" -> copy(tunnelWorkerUrl = value as? String)
        "outboundProxyEnabled" -> copy(outboundProxyEnabled = value as? Boolean)
        "outboundProxyUrl" -> copy(outboundProxyUrl = value as? String)
        "outboundNoProxy" -> copy(outboundNoProxy = value as? String)
        "appName" -> copy(appName = value as? String)
        "appLogoUrl" -> copy(appLogoUrl = value as? String)
        "navVisibility" -> copy(navVisibility = value as? JSONObject)
        "displayCurrency" -> copy(displayCurrency = value as? JSONObject)
        "autoUpdate" -> copy(autoUpdate = value as? Boolean)
        else -> this
    }

}