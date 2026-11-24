package go.ninerouter.app

import android.content.Context
import org.json.JSONArray
import org.json.JSONObject
import java.net.URLEncoder

/**
 * Typed dashboard API methods, one per endpoint the native screens call.
 *
 * [ApiClient] owns the HTTP plumbing — auth, error shaping, timeout — and
 * this class owns the vocabulary: one method per endpoint, with the request
 * body and response fields named so a caller never has to know the JSON shape.
 * A screen that wants the tunnel status calls [tunnelStatus], not
 * `apiClient.get("/api/tunnel/status")`, and gets a [TunnelStatus] rather than
 * a `JSONObject` it has to dig through.
 *
 * Every method is a `suspend fun` and every call runs on IO. The screens that
 * call these are already coroutine-aware (they collect state in a
 * `lifecycleScope`), so no additional threading is needed here.
 *
 * Adding a new endpoint: add the method here, add the response data class in
 * the same file, and the screen that uses it. Do not add a method to
 * [ApiClient] — that class is the transport, not the vocabulary.
 */
class DashboardApi(private val api: ApiClient) {

    /**
     * An API bound to the gateway the operator's settings point at.
     *
     * The client holds the destination and cannot be re-pointed, so a screen
     * that must talk to a particular instance builds its own client with that
     * instance's port and passes it in — the same way every other screen gets
     * its API. There is deliberately no `ApiClient(context)` overload: it would
     * silently default to the primary gateway, which is the wrong one for a
     * screen that just said which instance it was acting on.
     */
    constructor(context: Context) : this(ApiClient(context))

    // ── Settings ────────────────────────────────────────────────────────

    /** The gateway's full settings object. Every field is optional. */
    suspend fun settings(): JSONObject? = when (val r = api.get("/api/settings")) {
        is ApiClient.Result.Ok -> r.body
        else -> null
    }
    /**
     * The project change log as markdown, from the same source the dashboard's
     * Change Log modal reads: the gateway's `/api/changelog`, with the GitHub
     * raw file as the fallback when the gateway is down.
     */
    suspend fun changelog(): String? =
        api.getText("/api/changelog")
            ?: api.getText("https://raw.githubusercontent.com/luqman-v1/9router-go/main/CHANGELOG.md")

    /**
     * Patches a subset of the gateway's settings.
     *
     * The gateway accepts a partial object and merges it into the stored
     * settings; a screen that only changes one field sends only that field.
     */
    suspend fun updateSettings(patch: JSONObject): ApiClient.Result = api.put("/api/settings", patch)

    // ── Tunnel (Cloudflare) ─────────────────────────────────────────────

    suspend fun tunnelStatus(): EndpointTunnelStatus = when (val r = api.get("/api/tunnel/status")) {
        is ApiClient.Result.Ok -> EndpointTunnelStatus.from(r.body)
        else -> EndpointTunnelStatus.offline()
    }

    suspend fun enableTunnel(payload: JSONObject = JSONObject()): ApiClient.Result =
        api.post("/api/tunnel/enable", payload)

    suspend fun disableTunnel(): ApiClient.Result = api.post("/api/tunnel/disable")

    suspend fun repairTunnelOrigin(): ApiClient.Result = api.post("/api/tunnel/repair-origin")

    // ── API Keys ────────────────────────────────────────────────────────

    suspend fun apiKeys(): List<ApiKeyEntry> = when (val r = api.getArray("/api/keys")) {
        is ArrayResult.Ok -> ApiKeyEntry.listFrom(r.items)
        else -> emptyList()
    }

    suspend fun createApiKey(name: String): ApiClient.Result =
        api.post("/api/keys", JSONObject().put("name", name))

    suspend fun deleteApiKey(id: String): ApiClient.Result =
        api.delete("/api/keys/$id")

    suspend fun rotateApiKey(id: String): ApiClient.Result =
        api.post("/api/keys/$id/rotate")

    suspend fun resetApiKeyQuota(id: String): ApiClient.Result =
        api.post("/api/keys/$id/reset-quota")

    suspend fun setApiKeyActive(id: String, active: Boolean): ApiClient.Result =
        api.put("/api/keys/$id/toggle", JSONObject().put("isActive", active))

    /** Updates a key's policy (name, rate limits, quota, expiry, metadata, plan). */
    suspend fun updateApiKeyPolicy(id: String, body: JSONObject): ApiClient.Result =
        api.put("/api/keys/$id", body)

    /** Gets the model allowlist for a key. */
    suspend fun getApiKeyModels(id: String): ApiClient.Result =
        api.get("/api/keys/$id/models")

    /** Sets the model allowlist for a key. */
    suspend fun setApiKeyModels(id: String, body: JSONObject): ApiClient.Result =
        api.put("/api/keys/$id/models", body)

    // ── Providers ───────────────────────────────────────────────────────

    suspend fun connections(): List<ProviderConnection> = when (val r = api.getArray("/api/connections")) {
        is ArrayResult.Ok -> ProviderConnection.listFrom(r.items)
        else -> emptyList()
    }

    /**
     * Adds an API-key connection for [provider]. `label` is the row's display
     * name and `apiKey` the credential; the server stores only a mask of it.
     */
    suspend fun createApiKeyConnection(
        provider: String,
        label: String,
        apiKey: String,
        priority: Int? = null,
        proxyPoolId: String? = null,
    ): ApiClient.Result =
        api.post(
            "/api/connections",
            JSONObject()
                .put("provider", provider)
                .put("authType", "apikey")
                .put("name", label)
                .put("apiKey", apiKey)
                .apply {
                    if (priority != null) put("priority", priority)
                    if (proxyPoolId != null) put("proxyPoolId", proxyPoolId)
                },
        )

    suspend fun testConnection(id: String): ApiClient.Result =
        api.post("/api/connections/$id/test")

    /**
     * Patches one connection: a partial body the gateway merges (`isActive`,
     * `name`, `priority`, `proxyPoolId`, `apiKey`, …). The gateway treats a
     * body of only `isActive` as a fast-path status write, so a toggle sends
     * just that field.
     */
    suspend fun updateConnection(id: String, body: JSONObject): ApiClient.Result =
        api.put("/api/connections/$id", body)

    /**
     * Moves a connection one slot up or down inside its provider pool. The
     * swap plus the 1..N renumbering happens server-side in one transaction,
     * so the pool can never end up with two rows sharing a priority.
     */
    suspend fun reorderConnection(id: String, direction: String): ApiClient.Result =
        api.post("/api/connections/$id/reorder", JSONObject().put("direction", direction))

    /**
     * Probes a raw API key against its provider without storing anything.
     * `supported=false` in the answer means this provider has no probe, so the
     * caller must not claim the key is invalid.
     */
    suspend fun validateProvider(provider: String, apiKey: String): ApiClient.Result =
        api.post(
            "/api/providers/validate",
            JSONObject().put("provider", provider).put("apiKey", apiKey),
        )

    /** The models one compatible connection's upstream lists. */
    suspend fun getConnectionModels(id: String): ApiClient.Result =
        api.get("/api/providers/$id/models")

    /** Renews a DeepSeek Web credential the gateway can refresh itself. */
    suspend fun renewDeepSeekCredential(id: String): ApiClient.Result =
        api.post("/api/connections/$id/renew-deepseek")

    /** Unbinds one connection from any proxy pool. */
    suspend fun unbindProxyPool(id: String): ApiClient.Result =
        updateConnection(id, JSONObject().put("proxyPoolId", JSONObject.NULL))

    /** The models one compatible connection's upstream lists. */
    suspend fun getConnectionModelsCompat(id: String): ApiClient.Result =
        api.get("/api/providers/$id/models")

    /**
     * Probes one model of a connection. The native list uses the shared
     * `/api/models/test` route (the same one the web "Test" button fires),
     * because the gateway has no per-connection test-model route; the
     * connection id is sent along so a future server-side split does not
     * change the call site.
     */
    suspend fun testModel(connectionId: String, modelId: String): ApiClient.Result =
        api.post(
            "/api/models/test",
            JSONObject().put("model", modelId).put("connectionId", connectionId),
        )

    /** The provider's custom-model rows (GET /api/models/custom). */
    suspend fun customModels(): ApiClient.Result = api.get("/api/models/custom")

    /** The per-provider disabled-model map (GET /api/models/disabled). */
    suspend fun disabledModels(): ApiClient.Result = api.get("/api/models/disabled")

    /** Adds or updates one custom model under [key] (`alias|id|llm`). */
    suspend fun saveCustomModel(key: String, value: JSONObject): ApiClient.Result =
        api.post("/api/models/custom", JSONObject().put("key", key).put("value", value))

    /** Removes one custom-model row by key. */
    suspend fun deleteCustomModel(key: String): ApiClient.Result =
        api.delete("/api/models/custom/" + java.net.URLEncoder.encode(key, "UTF-8"))

    /** Replaces a provider's disabled-model list. */
    suspend fun saveDisabledModels(provider: String, ids: List<String>): ApiClient.Result =
        api.put(
            "/api/models/disabled/" + java.net.URLEncoder.encode(provider, "UTF-8"),
            JSONObject().put("disabledModels", JSONArray(ids)),
        )

    /** Per-model capabilities (vision/reasoning/free/…) for one provider. */
    suspend fun modelCaps(provider: String): ApiClient.Result =
        api.get("/api/models/caps?provider=" + java.net.URLEncoder.encode(provider, "UTF-8"))

    /** Deprecation entries for one provider. */
    suspend fun modelDeprecations(provider: String): ApiClient.Result =
        api.get("/api/models/deprecations?provider=" + java.net.URLEncoder.encode(provider, "UTF-8"))

    /** Re-reads a provider's upstream catalogue into the gateway's cache. */
    suspend fun syncProviderModels(provider: String): ApiClient.Result =
        api.post("/api/models/sync?provider=" + java.net.URLEncoder.encode(provider, "UTF-8"))

    /** Folds a list of dead model ids into the provider's disabled list. */
    suspend fun autoDisableModels(provider: String, models: List<String>): ApiClient.Result =
        api.post(
            "/api/models/auto-disable",
            JSONObject().put("provider", provider).put("models", JSONArray(models)),
        )

    /** The provider's header overrides, with the registry baseline pre-merged. */
    suspend fun providerOverrides(provider: String): ApiClient.Result =
        api.get("/api/providers/" + java.net.URLEncoder.encode(provider, "UTF-8") + "/overrides")

    /** Saves the provider's custom headers ({ headers: {name: value} }). */
    suspend fun saveProviderOverrides(provider: String, headers: JSONObject): ApiClient.Result =
        api.put(
            "/api/providers/" + java.net.URLEncoder.encode(provider, "UTF-8") + "/overrides",
            JSONObject().put("headers", headers),
        )

    /**
     * Restores the dashboard password to the gateway default.
     *
     * No current password is sent: the caller by definition does not know it.
     * The gateway gates this on its own terms (local CLI token + loopback), so
     * a success means the hash was deleted and the default is in force; a
     * failure is refused at the gateway, not by the app.
     *
     * `{"confirm":true}` is not ceremony: the route is reachable without a
     * session because it exists for an operator who is locked out, and the body
     * is what tells an accidental call from a deliberate reset. It is also
     * rate-limited and refused from a non-local peer, so a failure here is the
     * gateway's own sentence rather than a silent no-op.
     */
    suspend fun resetPassword(): ApiClient.Result =
        api.post("/api/auth/reset-password", JSONObject().put("confirm", true))

    /** The provider registry's display metadata (catalog the detail header reads). */
    suspend fun providerCatalog(): ApiClient.Result = api.get("/api/providers/catalog")

    /** Suggested free models from a provider's public catalog (proxy fetch). */
    suspend fun suggestedModels(url: String, type: String): ApiClient.Result =
        api.get(
            "/api/providers/suggested-models?url=" + java.net.URLEncoder.encode(url, "UTF-8") +
                "&type=" + java.net.URLEncoder.encode(type, "UTF-8"),
        )

    suspend fun deleteConnection(id: String): ApiClient.Result =
        api.delete("/api/connections/$id")

    suspend fun providerNodes(connectionId: String): List<ProviderNode> =
        when (val r = api.getArray("/api/provider-nodes?connectionId=$connectionId")) {
            is ArrayResult.Ok -> ProviderNode.listFrom(r.items)
            else -> emptyList()
        }

    // ── Usage ───────────────────────────────────────────────────────────

    /** The compact totals the Usage KPI cards render. */
    suspend fun usageStats(period: String = "24h"): UsageStats =
        when (val r = api.get("/api/usage/stats?period=$period")) {
            is ApiClient.Result.Ok -> UsageStats.from(r.body)
            else -> UsageStats.empty()
        }

    /**
     * The full usage payload: the totals plus success rate, cost, the
     * per-provider and per-model breakdowns, and the recent request feed.
     */
    suspend fun usageDetails(period: String = "24h"): UsageDetails =
        when (val r = api.get("/api/usage/stats?period=$period&views=full")) {
            is ApiClient.Result.Ok -> UsageDetails.from(r.body)
            else -> UsageDetails.empty()
        }

    /**
     * The Request Details table's page. The web pins `limit=20` and only
     * shows pagination past 50 rows, so the page size is a constant here
     * rather than a caller's guess.
     */
    suspend fun usageRequestDetails(period: String = "24h", offset: Int = 0, limit: Int = DETAILS_LIMIT):
        RequestDetailsPage =
        when (val r = api.get("/api/usage/request-details?period=$period&limit=$limit&offset=$offset")) {
            is ApiClient.Result.Ok -> RequestDetailsPage.from(r.body)
            else -> RequestDetailsPage.empty()
        }

    /** One request's full payload, for the detail sheet the web's `View` opens. */
    suspend fun usageRequestDetail(id: String): JSONObject? =
        (api.get("/api/usage/request-details/${android.net.Uri.encode(id)}")
            as? ApiClient.Result.Ok)?.body?.optJSONObject("detail")

    /** The prompt/semantic cache stats plus their hourly trend and tables. */
    suspend fun cacheStats(period: String = "24h"): JSONObject? =
        (api.get("/api/cache?period=$period") as? ApiClient.Result.Ok)?.body

    companion object {
        /** The web's hardcoded page size for the Request Details table. */
        const val DETAILS_LIMIT = 20
    }

    // ── Quota ───────────────────────────────────────────────────────────

    suspend fun connectionUsage(connectionId: String): ConnectionUsage = when (val r = api.get("/api/connections/$connectionId/usage")) {
        is ApiClient.Result.Ok -> ConnectionUsage.from(r.body)
        else -> ConnectionUsage.empty()
    }

    /**
     * The per-quota rows the Quota Tracker renders: the gateway's live usage
     * read for one connection, which is a named map (`session (5h)`, `weekly`,
     * a model lock, …) rather than one flat token number.
     *
     * The flat [connectionUsage] shape is kept because a provider the gateway
     * has no live fetcher for still answers with nothing here, and the row's
     * fallback is the flat count of what the gateway recorded.
     */
    suspend fun connectionUsageRows(connectionId: String): List<QuotaRow> =
        when (val r = api.get("/api/usage/$connectionId")) {
            is ApiClient.Result.Ok -> QuotaRow.listFrom(
                r.body.optJSONObject("quotas")
                    ?: r.body.optJSONObject("usage")
                    ?: r.body,
            )
            else -> emptyList()
        }

    /**
     * The Codex reset-credit list, fetched when the sheet opens rather than on
     * the refresh cycle: the list is what the operator reads before choosing,
     * and polling it would spend the same request once per connection per
     * minute for data nobody looks at.
     */
    suspend fun codexResetCredits(connectionId: String): JSONObject? =
        (api.get("/api/usage/$connectionId/reset-credits") as? ApiClient.Result.Ok)?.body

    /**
     * Consumes one Codex reset credit.
     *
     * The idempotency key is a per-attempt UUID and the caller owns it: it is
     * what stops a tapped-twice button from burning two credits, which is the
     * one mistake on this page an operator cannot undo.
     */
    suspend fun codexConsumeReset(
        connectionId: String,
        selectionToken: String,
        idempotencyKey: String,
    ): ApiClient.Result = api.post(
        "/api/usage/$connectionId/reset-credits/consume",
        JSONObject()
            .put("selectionToken", selectionToken)
            .put("idempotencyKey", idempotencyKey),
    )

    /** The GLM reset cards, fetched when the sheet opens (provider `glm` only). */
    suspend fun glmResetCards(connectionId: String): JSONObject? =
        (api.get("/api/usage/$connectionId/glm-reset-cards") as? ApiClient.Result.Ok)?.body

    /** Redeems one GLM reset card. No idempotency key: GLM rejects a replay itself. */
    suspend fun glmRedeemReset(
        connectionId: String,
        recordId: String,
        type: String,
    ): ApiClient.Result = api.post(
        "/api/usage/$connectionId/glm-reset-cards",
        JSONObject().put("recordId", recordId).put("type", type),
    )

    // ── Combos ──────────────────────────────────────────────────────────

    suspend fun combos(): List<ComboEntry> = when (val r = api.getArray("/api/combos")) {
        is ArrayResult.Ok -> ComboEntry.listFrom(r.items)
        else -> emptyList()
    }

    suspend fun createCombo(body: JSONObject): ApiClient.Result = api.post("/api/combos", body)

    suspend fun deleteCombo(id: String): ApiClient.Result = api.delete("/api/combos/$id")

    suspend fun headroomStatus(): ApiClient.Result = api.get("/api/headroom/status")

    /** Starts the headroom proxy process (a no-op when it is already up). */
    suspend fun headroomStart(): ApiClient.Result = api.post("/api/headroom/start")

    /** Stops the headroom proxy process. */
    suspend fun headroomStop(): ApiClient.Result = api.post("/api/headroom/stop")

    /** Stops and starts the headroom proxy process. */
    suspend fun headroomRestart(): ApiClient.Result = api.post("/api/headroom/restart")

    /** The tail of the headroom install log, for the on-screen preview. */
    suspend fun headroomLog(): ApiClient.Result = api.get("/api/headroom/extras?log=1")

    // ── Console Log ─────────────────────────────────────────────────────

    suspend fun consoleLogs(): ApiClient.Result = api.get("/api/translator/console-logs")

    // ── Security ────────────────────────────────────────────────────────

    suspend fun vaultStatus(): ApiClient.Result = api.get("/api/vault/status")

    /**
     * Re-wraps every data-encryption key under [masterKey] (a base64 32-byte
     * value). The gateway answers 400 while the vault is disabled, and reports
     * `{status, rewrapped, failures}` on success.
     */
    suspend fun rotateVault(masterKey: String): ApiClient.Result =
        api.post("/api/vault/rotate", JSONObject().put("masterKey", masterKey))

    /**
     * Lists the guardrail policies of one scope. The gateway's list route
     * requires `scope` (global/provider/model/chain/apikey) and hides nothing:
     * policies bound to a single provider or key live under their own scope
     * id, so a scope-less read is impossible by design.
     */
    suspend fun guardrailPolicies(scope: String): List<GuardrailPolicy> =
        when (val r = api.getArray("/api/guardrails/policies?scope=$scope")) {
            is ArrayResult.Ok -> GuardrailPolicy.listFrom(r.items)
            else -> emptyList()
        }

    suspend fun createGuardrailPolicy(body: JSONObject): ApiClient.Result =
        api.post("/api/guardrails/policies", body)

    suspend fun deleteGuardrailPolicy(id: String): ApiClient.Result =
        api.delete("/api/guardrails/policies/$id")

    /** The guardrail audit log: the last [limit] decisions the engine made. */
    suspend fun guardrailLogs(limit: Int = 50): List<GuardrailLog> =
        when (val r = api.getArray("/api/guardrails/logs?limit=$limit")) {
            is ArrayResult.Ok -> GuardrailLog.listFrom(r.items)
            else -> emptyList()
        }

    // ── Persona / Jailbreak ─────────────────────────────────────────────

    suspend fun jailbreakPresets(): List<JailbreakPreset> = when (val r = api.getArray("/api/jailbreak/presets")) {
        is ArrayResult.Ok -> JailbreakPreset.listFrom(r.items)
        else -> emptyList()
    }

    /**
     * Writes the jailbreak preset library back. The gateway's route is a PUT
     * that accepts the full document set; the Android screens only ever need
     * the presets, so the body carries them.
     */
    suspend fun saveJailbreak(body: JSONObject): ApiClient.Result = api.put("/api/jailbreak", body)

    /** Deletes one preset from the library. */
    suspend fun deleteJailbreakPreset(id: String): ApiClient.Result =
        api.delete("/api/jailbreak/presets/$id")

    /** Imports a preset collection from a repository or any http(s) URL. */
    suspend fun importJailbreak(target: String, name: String = ""): ApiClient.Result =
        api.post(
            "/api/jailbreak/import",
            JSONObject().put("target", target).put("name", name),
        )

    /**
     * The per-model bindings the operator armed. An empty map is a valid
     * answer — no binding has been made — not a failure.
     */
    suspend fun jailbreakModels(): JSONObject = when (val r = api.get("/api/jailbreak/models")) {
        is ApiClient.Result.Ok -> r.body
        else -> JSONObject()
    }

    // ── Plans ───────────────────────────────────────────────────────────

    suspend fun plans(): List<PlanEntry> = when (val r = api.getArray("/api/plans")) {
        is ArrayResult.Ok -> PlanEntry.listFrom(r.items)
        else -> emptyList()
    }

    suspend fun createPlan(body: JSONObject): ApiClient.Result = api.post("/api/plans", body)

    suspend fun deletePlan(id: String): ApiClient.Result = api.delete("/api/plans/$id")

    // ── Media Providers ─────────────────────────────────────────────────

    suspend fun mediaConnections(kind: String): List<ProviderConnection> =
        when (val r = api.getArray("/api/connections?kind=$kind")) {
            is ArrayResult.Ok -> ProviderConnection.listFrom(r.items)
            else -> emptyList()
        }

    // ── Proxy Pools ─────────────────────────────────────────────────────

    /**
     * The proxy pools. The gateway wraps the list in a `proxyPools` envelope;
     * the unwrap lives here so no caller knows the envelope exists.
     *
     * `includeUsage=true` is what the dashboard sends: without it the gateway
     * omits `boundConnectionCount`, and the page's "N bound" column would read
     * zero for every pool.
     */
    suspend fun proxyPools(includeUsage: Boolean = true): List<ProxyPool> =
        when (val r = api.get("/api/proxy-pools${if (includeUsage) "?includeUsage=true" else ""}")) {
            is ApiClient.Result.Ok -> ProxyPool.listFrom(r.body.optJSONArray("proxyPools") ?: JSONArray())
            else -> emptyList()
        }

    suspend fun createProxyPool(body: JSONObject): ApiClient.Result = api.post("/api/proxy-pools", body)

    /**
     * Updates a pool. The dashboard's row toggle sends `{isActive}` alone and
     * the edit form sends the whole payload, so the body is left to the caller
     * rather than assembled from a half-known field set.
     */
    suspend fun updateProxyPool(id: String, body: JSONObject): ApiClient.Result =
        api.put("/api/proxy-pools/$id", body)

    suspend fun deleteProxyPool(id: String): ApiClient.Result = api.delete("/api/proxy-pools/$id")

    suspend fun testProxyPool(id: String): ApiClient.Result = api.post("/api/proxy-pools/$id/test")

    // ── Proxy Pools: relay deployment ────────────────────────────────────
    //
    // The four edge relays, one endpoint each. Every one takes a
    // single-use credential and returns a `deployUrl` (or `proxyUrl`) the
    // operator can copy; none of them stores the token, so the caller sends
    // exactly what the dashboard's form sends and nothing more.

    suspend fun deployVercelRelay(body: JSONObject): ApiClient.Result =
        api.post("/api/proxy-pools/vercel-deploy", body)

    suspend fun deployCloudflareRelay(body: JSONObject): ApiClient.Result =
        api.post("/api/proxy-pools/cloudflare-deploy", body)

    suspend fun deployDenoRelay(body: JSONObject): ApiClient.Result =
        api.post("/api/proxy-pools/deno-deploy", body)

    suspend fun deployNetlifyRelay(body: JSONObject): ApiClient.Result =
        api.post("/api/proxy-pools/netlify-deploy", body)

    // ── CLI Tools ───────────────────────────────────────────────────────

    suspend fun cliToolsStatuses(): ApiClient.Result = api.get("/api/cli-tools/statuses")
}

// ── Response data classes ───────────────────────────────────────────────

/**
 * The tunnel status the Endpoint page renders.
 *
 * Enabled means the configuration says on, running means the process is alive,
 * and the public URL is what an operator can reach the gateway on from outside
 * the phone.
 */
data class EndpointTunnelStatus(
    val tunnelEnabled: Boolean = false,
    val tunnelRunning: Boolean = false,
    val tunnelState: String = "",
    val tunnelUrl: String = "",
    val publicUrl: String = "",
    val tunnelPreviousUrl: String = "",
    val tunnelMode: String = "quick",
    val tunnelShortId: String = "",
    val tunnelCustomDomain: String = "",
    val tunnelToken: String = "",
    val tunnelCfApiToken: String = "",
    val tunnelWorkerUrl: String = "",
) {
    companion object {
        fun from(body: JSONObject): EndpointTunnelStatus = EndpointTunnelStatus(
            tunnelEnabled = body.optJSONObject("tunnel")?.optBoolean("enabled", false) ?: false,
            tunnelRunning = body.optJSONObject("tunnel")?.optBoolean("running", false) ?: false,
            tunnelState = body.optJSONObject("tunnel")?.optString("state", "").orEmpty(),
            tunnelUrl = body.optJSONObject("tunnel")?.optString("tunnelUrl", "").orEmpty(),
            publicUrl = body.optJSONObject("tunnel")?.optString("publicUrl", "").orEmpty(),
            tunnelPreviousUrl = body.optJSONObject("tunnel")?.optString("previousUrl", "").orEmpty(),
            tunnelMode = body.optJSONObject("tunnel")?.optString("mode", "quick").orEmpty(),
            tunnelShortId = body.optJSONObject("tunnel")?.optString("shortId", "").orEmpty(),
            tunnelCustomDomain = body.optJSONObject("tunnel")?.optString("customDomain", "").orEmpty(),
            tunnelToken = body.optJSONObject("tunnel")?.optString("token", "").orEmpty(),
            tunnelCfApiToken = body.optJSONObject("tunnel")?.optString("cfApiToken", "").orEmpty(),
            tunnelWorkerUrl = body.optJSONObject("tunnel")?.optString("workerUrl", "").orEmpty(),
        )

        /** The state when the gateway is unreachable or has no tunnel configured. */
        fun offline() = EndpointTunnelStatus()
    }
}

/**
 * One client API key. The gateway returns these as an array of objects with
 * the fields the Endpoint page's key table renders.
 */
data class ApiKeyEntry(
    val id: String,
    val name: String,
    val key: String,
    val keyDisplay: String,
    val isActive: Boolean,
    val usedTokens: Long,
    val tokenQuota: Long,
    val usedCount: Long,
    val rateLimitRpm: Int,
    val rateLimitTpm: Int,
    val rateLimitConcurrency: Int,
    val queueTimeoutMs: Long,
    val expiresAt: String,
    val metadata: String,
    val planId: String,
    val alertPct: Int,
    val hardCutoff: Boolean,
    val createdAt: String,
) {
    companion object {
        fun from(body: JSONObject): ApiKeyEntry = ApiKeyEntry(
            id = body.optString("id", ""),
            name = body.optString("name", ""),
            key = body.optString("key", ""),
            keyDisplay = body.optString("keyDisplay", body.optString("key", "")),
            isActive = body.optBoolean("isActive", true),
            usedTokens = body.optLong("usedTokens", 0),
            tokenQuota = body.optLong("tokenQuota", 0),
            usedCount = body.optLong("usedCount", 0),
            rateLimitRpm = body.optInt("rateLimitRpm", 0),
            rateLimitTpm = body.optInt("rateLimitTpm", 0),
            rateLimitConcurrency = body.optInt("rateLimitConcurrency", 0),
            queueTimeoutMs = body.optLong("queueTimeoutMs", 0),
            expiresAt = body.optString("expiresAt", ""),
            metadata = body.optString("metadata", ""),
            planId = body.optString("planId", ""),
            alertPct = body.optInt("alertPct", 0),
            hardCutoff = body.optBoolean("hardCutoff", false),
            createdAt = body.optString("createdAt", ""),
        )

        fun listFrom(arr: JSONArray): List<ApiKeyEntry> = (0 until arr.length())
            .map { from(arr.getJSONObject(it)) }
    }
}

/**
 * One provider connection: a configured upstream AI provider.
 *
 * `authType` is `oauth` or `apikey` (the server's spelling) and renders as a
 * badge. `email` identifies an OAuth account. `lastError` is the most recent
 * failure the gateway recorded for this connection; blank means none.
 * `apiKeyMasked` carries a never-secret hint of the stored credential.
 *
 * The server sanitizes rows before they leave (`sanitizeProviderConnection`),
 * so every field below is a safe hint: secrets never cross the wire, and the
 * operational fields (`testStatus`, cooldown stamps, `providerSpecificData`)
 * are present only when the stored row carries them — the safe defaults here
 * are the "no such field on file" state, not invented values.
 */
data class ProviderConnection(
    val id: String,
    val provider: String,
    val label: String,
    val isActive: Boolean,
    val modelCount: Int,
    val authType: String,
    val email: String,
    val lastError: String,
    val apiKeyMasked: String,
    val priority: Int = 0,
    val testStatus: String = "",
    val effectiveStatus: String = "",
    val displayName: String = "",
    val lastErrorModel: String = "",
    val assignedModel: String = "",
    val providerSpecificData: JSONObject? = null,
    val rateLimitedUntil: String = "",
    val modelLocks: Map<String, String> = emptyMap(),
    val createdAt: String = "",
    val updatedAt: String = "",
) {
    /** True when the connection authenticates with OAuth rather than a key. */
    val isOAuth: Boolean get() = authType == "oauth"

    /**
     * The pool slot this row holds, `1` when the server sent no priority.
     * Rendering a bare 0 for a NULL-priority row would read as "top of the
     * pool", which a row the server never ranked has not earned.
     */
    val priorityOrOne: Int get() = if (priority > 0) priority else 1

    companion object {
        fun from(body: JSONObject): ProviderConnection = ProviderConnection(
            id = body.optString("id", ""),
            provider = body.optString("provider", ""),
            label = body.optString("label", body.optString("name", body.optString("provider", ""))),
            isActive = when (val raw = body.opt("isActive")) {
                is Number -> raw.toInt() == 1
                is Boolean -> raw
                else -> true
            },
            modelCount = body.optInt("modelCount", 0),
            authType = body.optString("authType", "apikey"),
            email = body.optString("email", ""),
            lastError = body.optString("lastError", "").orEmpty(),
            apiKeyMasked = body.optString("apiKeyMasked", "").orEmpty(),
            priority = body.optInt("priority", 0),
            testStatus = body.optString("testStatus", ""),
            effectiveStatus = body.optString("effectiveStatus", ""),
            displayName = body.optString("displayName", ""),
            lastErrorModel = body.optString("lastErrorModel", ""),
            assignedModel = body.optString("assignedModel", ""),
            providerSpecificData = body.optJSONObject("providerSpecificData"),
            rateLimitedUntil = body.optString("rateLimitedUntil", ""),
            modelLocks = body.let { b ->
                val locks = mutableMapOf<String, String>()
                b.keys().asSequence().filter { it.startsWith("modelLock_") }.forEach { key ->
                    val v = b.opt(key)
                    if (v is String) locks[key] = v
                }
                locks
            },
            createdAt = body.optString("createdAt", ""),
            updatedAt = body.optString("updatedAt", ""),
        )

        fun listFrom(arr: JSONArray): List<ProviderConnection> = (0 until arr.length())
            .map { from(arr.getJSONObject(it)) }
    }
}


/** One model node within a provider connection. */
data class ProviderNode(
    val id: String,
    val model: String,
    val isActive: Boolean,
) {
    companion object {
        fun from(body: JSONObject): ProviderNode = ProviderNode(
            id = body.optString("id", ""),
            model = body.optString("model", ""),
            isActive = body.optBoolean("isActive", true),
        )

        fun listFrom(arr: JSONArray): List<ProviderNode> = (0 until arr.length())
            .map { from(arr.getJSONObject(it)) }
    }
}

/** Aggregated usage stats for a time period — the Usage page's KPI cards. */
data class UsageStats(
    val totalRequests: Long,
    val totalTokens: Long,
    val errorCount: Long,
    val avgLatencyMs: Long,
) {
    companion object {
        fun from(body: JSONObject): UsageStats {
            val prompt = body.optLong("totalPromptTokens", 0)
            val completion = body.optLong("totalCompletionTokens", 0)
            val cached = body.optLong("totalCachedTokens", 0)
            return UsageStats(
                totalRequests = body.optLong("totalRequests", 0),
                totalTokens = prompt + completion + cached,
                errorCount = body.optLong("totalErrors", body.optLong("errorCount", 0)),
                avgLatencyMs = recentAvgLatency(body),
            )
        }

        /**
         * The response carries no top-level avg latency; the KPI card derives
         * one from the recent feed's recorded latencies, the same rows the
         * recent-requests list shows.
         */
        private fun recentAvgLatency(body: JSONObject): Long {
            val recent = body.optJSONArray("recentRequests") ?: return 0
            var sum = 0L
            var count = 0L
            for (i in 0 until recent.length()) {
                val latency = recent.getJSONObject(i).optLong("latencyMs", 0)
                if (latency > 0) {
                    sum += latency
                    count++
                }
            }
            return if (count == 0L) 0 else sum / count
        }

        fun empty() = UsageStats(0, 0, 0, 0)
    }
}

/** One row of the recent request feed. */
data class UsageRecentRequest(
    val timestamp: String,
    val model: String,
    val provider: String,
    val promptTokens: Long,
    val completionTokens: Long,
    val cachedTokens: Long,
    val status: String,
    val latencyMs: Long,
) {
    companion object {
        fun from(body: JSONObject): UsageRecentRequest = UsageRecentRequest(
            timestamp = body.optString("timestamp", ""),
            model = body.optString("model", ""),
            provider = body.optString("provider", ""),
            promptTokens = body.optLong("promptTokens", 0),
            completionTokens = body.optLong("completionTokens", 0),
            cachedTokens = body.optLong("cachedTokens", 0),
            status = body.optString("status", ""),
            latencyMs = body.optLong("latencyMs", 0),
        )

        fun listFrom(arr: JSONArray): List<UsageRecentRequest> = (0 until arr.length())
            .map { from(arr.getJSONObject(it)) }
    }
}

/** One provider (or model) bucket inside a usage breakdown map. */
data class UsageBucket(
    val name: String,
    val requests: Long,
    val promptTokens: Long,
    val completionTokens: Long,
    val cachedTokens: Long,
    val cost: Double,
) {
    /** The bucket's total, the same sum the KPI card's token figure uses. */
    val tokens: Long get() = promptTokens + completionTokens + cachedTokens

    companion object {
        fun from(name: String, body: JSONObject): UsageBucket = UsageBucket(
            name = name,
            requests = body.optLong("requests", 0),
            promptTokens = body.optLong("promptTokens", 0),
            completionTokens = body.optLong("completionTokens", 0),
            cachedTokens = body.optLong("cachedTokens", 0),
            cost = body.optDouble("cost", 0.0),
        )
    }
}

/**
 * The full usage payload the Usage page renders: the KPI totals, the success
 * rate and cost the web dashboard adds, per-provider and per-model breakdowns,
 * the recent request feed, and the provider the last error came from.
 */
/**
 * One row of the Request Details table, the web's 12-column row reduced to
 * what a card can carry without truncating: when, who, which provider and
 * model, how long, what it cost, and the two badges the operator scans for
 * (loop warning, tokens saved).
 */
data class RequestDetailRow(
    val id: String,
    val timestamp: String,
    val provider: String,
    val model: String,
    val account: String,
    val person: String,
    val statusCode: Int,
    val status: String,
    val durationMs: Long,
    val ttftMs: Long?,
    val cost: Double,
    val promptTokens: Long,
    val completionTokens: Long,
    val savedTokens: Long,
    val loopWarning: Boolean,
    val detailError: String,
) {
    companion object {
        fun from(body: JSONObject): RequestDetailRow = RequestDetailRow(
            id = body.optString("id", body.optString("requestId", "")),
            timestamp = body.optString("timestamp", body.optString("createdAt", "")),
            provider = body.optString("provider", ""),
            model = body.optString("model", ""),
            account = body.optString("account", body.optString("accountEmail", "")),
            person = body.optString("person", body.optString("persona", "")),
            statusCode = body.optInt("statusCode", body.optInt("status", 0)),
            status = body.optString("status", ""),
            durationMs = body.optLong("durationMs", 0),
            ttftMs = if (body.isNull("ttftMs")) null else body.optLong("ttftMs", 0).takeIf { it > 0 },
            cost = body.optDouble("cost", 0.0),
            promptTokens = body.optLong("promptTokens", 0),
            completionTokens = body.optLong("completionTokens", 0),
            savedTokens = body.optLong("savedTokens", 0),
            loopWarning = body.optBoolean("loopWarning", false),
            // The web has 14 status codes and a separate error field; a row's
            // error is whichever of the two the gateway filled in.
            detailError = body.optString("error", body.optString("detailError", "")),
        )

        fun listFrom(arr: JSONArray): List<RequestDetailRow> =
            (0 until arr.length()).map { from(arr.getJSONObject(it)) }
    }
}

/** One page of the Request Details table, with the total the header shows. */
data class RequestDetailsPage(
    val rows: List<RequestDetailRow>,
    val total: Int,
) {
    companion object {
        fun from(body: JSONObject): RequestDetailsPage = RequestDetailsPage(
            rows = RequestDetailRow.listFrom(
                body.optJSONArray("requests")
                    ?: body.optJSONArray("details")
                    ?: body.optJSONArray("rows")
                    ?: JSONArray(),
            ),
            total = body.optInt("total", body.optInt("totalRecorded", 0)),
        )

        fun empty() = RequestDetailsPage(emptyList(), 0)
    }
}

data class UsageDetails(
    val stats: UsageStats,
    val successRate: Double?,
    val totalCost: Double,
    val totalPromptTokens: Long,
    val totalCompletionTokens: Long,
    val totalCachedTokens: Long,
    val byProvider: List<UsageBucket>,
    val byModel: List<UsageBucket>,
    val recentRequests: List<UsageRecentRequest>,
    val errorProvider: String,
) {
    companion object {
        fun from(body: JSONObject): UsageDetails {
            val rate = if (body.isNull("successRate")) null else body.optDouble("successRate")
            return UsageDetails(
                stats = UsageStats.from(body),
                successRate = rate,
                totalCost = body.optDouble("totalCost", 0.0),
                totalPromptTokens = body.optLong("totalPromptTokens", 0),
                totalCompletionTokens = body.optLong("totalCompletionTokens", 0),
                totalCachedTokens = body.optLong("totalCachedTokens", 0),
                byProvider = bucketsFrom(body.optJSONObject("byProvider")),
                byModel = bucketsFrom(body.optJSONObject("byModel")),
                recentRequests = UsageRecentRequest.listFrom(
                    body.optJSONArray("recentRequests") ?: JSONArray(),
                ),
                errorProvider = body.optString("errorProvider", "").orEmpty(),
            )
        }

        private fun bucketsFrom(obj: JSONObject?): List<UsageBucket> {
            obj ?: return emptyList()
            return obj.keys().asSequence()
                .map { UsageBucket.from(it, obj.getJSONObject(it)) }
                .sortedByDescending { it.requests }
                .toList()
        }

        fun empty() = UsageDetails(
            UsageStats.empty(), null, 0.0, 0, 0, 0,
            emptyList(), emptyList(), emptyList(), "",
        )
    }
}

/** Quota usage for a single provider connection. */
data class ConnectionUsage(
    val usedTokens: Long,
    val tokenQuota: Long,
    val usedRequests: Long,
    val requestQuota: Long,
) {
    /** 0–100 percent of the token quota consumed, for a progress bar. */
    val tokenPercent: Int
        get() = if (tokenQuota <= 0) 0 else ((usedTokens * 100) / tokenQuota).toInt().coerceIn(0, 100)

    /** 0–100 percent of the request quota consumed. */
    val requestPercent: Int
        get() = if (requestQuota <= 0) 0 else ((usedRequests * 100) / requestQuota).toInt().coerceIn(0, 100)

    companion object {
        fun from(body: JSONObject): ConnectionUsage = ConnectionUsage(
            usedTokens = body.optLong("usedTokens", 0),
            tokenQuota = body.optLong("tokenQuota", 0),
            usedRequests = body.optLong("usedRequests", 0),
            requestQuota = body.optLong("requestQuota", 0),
        )

        fun empty() = ConnectionUsage(0, 0, 0, 0)
    }
}

/**
 * One named quota row the gateway reports for a connection: a label ("session
 * (5h)", "weekly", a model name) plus a used / total pair and, when the
 * provider reports it, an explicit percent remaining.
 *
 * The percent the Quota Tracker colours and sorts by is the *remaining* share,
 * matching the web dashboard's `getRemainingPercentage`. `usedPercent` is what
 * a progress bar drawn as "how much is gone" wants, which is the bar this
 * screen draws.
 */
data class QuotaRow(
    val name: String,
    val used: Double,
    val total: Double,
    val remainingPercent: Int?,
    val unlimited: Boolean,
    /** Milliseconds until this window resets, when the gateway says so. */
    val resetInMs: Long? = null,
    /** A credit balance, not a quota window: it renders blue, never as a bar. */
    val isCredit: Boolean = false,
) {
    /**
     * The colour band the web picks by *remaining* percentage: green above 70,
     * amber from 30, red below. A row with no percentage is **grey**, not red —
     * an unknown is not an exhausted quota, and painting it red sends the
     * operator chasing a problem that does not exist.
     */
    val band: QuotaBand
        get() = when {
            remainingPercent == null -> QuotaBand.UNKNOWN
            remainingPercent > 70 -> QuotaBand.GOOD
            remainingPercent >= 30 -> QuotaBand.WARNING
            else -> QuotaBand.LOW
        }

    /** 0–100 percent of the quota consumed; 0 when the row does not say. */
    val usedPercent: Int
        get() = when {
            unlimited -> 0
            remainingPercent != null -> (100 - remainingPercent).coerceIn(0, 100)
            total > 0 -> ((used * 100) / total).toInt().coerceIn(0, 100)
            else -> 0
        }

    companion object {
        fun listFrom(quotas: JSONObject?): List<QuotaRow> {
            quotas ?: return emptyList()
            return quotas.keys().asSequence().map { name ->
                val obj = quotas.optJSONObject(name) ?: JSONObject()
                val remaining = when {
                    obj.has("remainingPercentage") -> obj.optInt("remainingPercentage", -1)
                    obj.has("remaining") -> obj.optInt("remaining", -1)
                    else -> -1
                }
                QuotaRow(
                    name = name,
                    used = obj.optDouble("used", 0.0),
                    total = obj.optDouble("total", 0.0),
                    remainingPercent = if (remaining >= 0) remaining else null,
                    unlimited = obj.optBoolean("unlimited", false),
                    // The gateway sends either an absolute ISO reset time or a
                    // remaining duration; both mean "when this window turns
                    // over", and the card shows whichever it has.
                    resetInMs = resetMillis(obj),
                    // A credit balance is not a window: the web renders it as a
                    // blue line, never as a consumed bar.
                    isCredit = obj.optBoolean("isCredit", false) ||
                        obj.optString("type").equals("credit", true),
                )
            }.sortedBy { it.name }.toList()
        }

        /** The reset time of one row, in milliseconds from now. */
        private fun resetMillis(obj: JSONObject): Long? {
            val iso = obj.optString("resetAt", obj.optString("resetTime", ""))
            if (iso.isNotBlank()) {
                runCatching { return java.time.Instant.parse(iso).toEpochMilli() }
            }
            val seconds = obj.optDouble("resetInSeconds", -1.0)
            return if (seconds >= 0) (seconds * 1000).toLong() else null
        }
    }
}

/** The colour band a quota row renders in, by remaining percentage. */
enum class QuotaBand { GOOD, WARNING, LOW, UNKNOWN }

/** One combo (model group with a strategy). */
data class ComboEntry(
    val id: String,
    val name: String,
    val strategy: String,
    val modelCount: Int,
) {
    companion object {
        fun from(body: JSONObject): ComboEntry = ComboEntry(
            id = body.optString("id", ""),
            name = body.optString("name", ""),
            strategy = body.optString("strategy", ""),
            modelCount = body.optJSONArray("models")?.length() ?: 0,
        )

        fun listFrom(arr: JSONArray): List<ComboEntry> = (0 until arr.length())
            .map { from(arr.getJSONObject(it)) }
    }
}

/**
 * One guardrail policy row (Security page). `config` is the JSON string the
 * gateway stores verbatim — `{detectors: [...], action: ...}` — so the
 * action/detectors are parsed where they are rendered rather than flattened
 * here, which would lose the detectors.
 */
data class GuardrailPolicy(
    val id: String,
    val name: String,
    val scope: String,
    val scopeId: String,
    val enabled: Boolean,
    val config: String,
    val createdAt: String,
) {
    /** `{detectors, action, customPatterns}` parsed out of [config]. */
    val detectors: List<String>
    val action: String

    init {
        val parsed = runCatching { JSONObject(config) }.getOrNull()
        val rawDetectors = parsed?.optJSONArray("detectors")
        detectors = if (rawDetectors == null) {
            emptyList()
        } else {
            (0 until rawDetectors.length()).map { rawDetectors.optString(it) }
        }
        action = parsed?.optString("action", "log_only").orEmpty().ifBlank { "log_only" }
    }

    companion object {
        fun from(body: JSONObject) = GuardrailPolicy(
            id = body.optString("id", ""),
            name = body.optString("name", ""),
            scope = body.optString("scope", "global"),
            scopeId = body.optString("scopeId", ""),
            enabled = body.optBoolean("enabled", true),
            config = body.optString("config", "{}"),
            createdAt = body.optString("createdAt", ""),
        )

        fun listFrom(arr: JSONArray): List<GuardrailPolicy> = (0 until arr.length())
            .map { from(arr.getJSONObject(it)) }
    }
}

/** One guardrail audit-log entry: which detector fired, with which action. */
data class GuardrailLog(
    val id: String,
    val detector: String,
    val direction: String,
    val action: String,
    val severity: String,
    val reason: String,
    val createdAt: String,
) {
    companion object {
        fun from(body: JSONObject) = GuardrailLog(
            id = body.optString("id", ""),
            detector = body.optString("detector", ""),
            direction = body.optString("direction", ""),
            action = body.optString("action", ""),
            severity = body.optString("severity", ""),
            reason = body.optString("reason", ""),
            createdAt = body.optString("createdAt", ""),
        )

        fun listFrom(arr: JSONArray): List<GuardrailLog> = (0 until arr.length())
            .map { from(arr.getJSONObject(it)) }
    }
}

/**
 * One jailbreak/persona preset (Persona page). The gateway's preset document
 * carries no enabled flag of its own — injection is decided by the resolver's
 * bindings and exclude rules — so the dot a row shows is whether the preset
 * holds a prompt at all.
 */
data class JailbreakPreset(
    val id: String,
    val name: String,
    val prompt: String,
    val kind: String,
    val keywordCount: Int,
) {
    companion object {
        fun from(body: JSONObject) = JailbreakPreset(
            id = body.optString("id", ""),
            name = body.optString("name", ""),
            prompt = body.optString("prompt", ""),
            kind = body.optString("kind", ""),
            keywordCount = body.optJSONArray("keywords")?.length() ?: 0,
        )

        fun listFrom(arr: JSONArray): List<JailbreakPreset> = (0 until arr.length())
            .map { from(arr.getJSONObject(it)) }
    }
}

/** One plan (policy template for API keys). */
data class PlanEntry(
    val id: String,
    val name: String,
    val tokenQuota: Long,
    val rpm: Int,
) {
    companion object {
        fun from(body: JSONObject) = PlanEntry(
            id = body.optString("id", ""),
            name = body.optString("name", ""),
            tokenQuota = body.optLong("tokenQuota", 0),
            rpm = body.optInt("rpm", 0),
        )

        fun listFrom(arr: JSONArray): List<PlanEntry> = (0 until arr.length())
            .map { from(arr.getJSONObject(it)) }
    }
}

/**
 * One proxy pool entry. `type` is the gateway's field name (`http`, `socks5`,
 * `vercel`, `cloudflare`, `deno`, `netlify`); the row labels it "protocol".
 * `testStatus` is `passed`/`failed`/`unknown`, and `latency` is what the last
 * test measured (0 when untested or failed — the gateway stores 0 there too).
 *
 * `noProxy`, `strictProxy`, `lastTestedAt` and `boundConnectionCount` are part
 * of the same row the dashboard renders and the same edit form it saves, so
 * they are read here rather than re-fetched per page: the Providers, Combos
 * and Media pages all badge a connection with this pool, and a proxy badge
 * that cannot see `noProxy` shows the wrong thing.
 */
data class ProxyPool(
    val id: String,
    val name: String,
    val type: String,
    val proxyUrl: String,
    val isActive: Boolean,
    val testStatus: String,
    val latencyMs: Long,
    val lastError: String,
    val noProxy: String = "",
    val strictProxy: Boolean = false,
    val lastTestedAt: String = "",
    val boundConnectionCount: Int = 0,
) {
    companion object {
        fun from(body: JSONObject) = ProxyPool(
            id = body.optString("id", ""),
            name = body.optString("name", ""),
            type = body.optString("type", "http"),
            proxyUrl = body.optString("proxyUrl", ""),
            isActive = body.optBoolean("isActive", false),
            testStatus = body.optString("testStatus", "unknown"),
            latencyMs = body.optLong("latency", 0L),
            lastError = body.optString("lastError", ""),
            noProxy = body.optString("noProxy", ""),
            strictProxy = body.optBoolean("strictProxy", false),
            lastTestedAt = body.optString("lastTestedAt", ""),
            boundConnectionCount = body.optInt("boundConnectionCount", 0),
        )

        fun listFrom(arr: JSONArray): List<ProxyPool> = (0 until arr.length())
            .map { from(arr.getJSONObject(it)) }
    }
}

/**
 * One provider's display metadata from the registry catalog; the provider
 * detail header renders `name`, `color`, `website` and the notice block.
 */
data class ProviderMeta(
    val id: String,
    val name: String,
    val alias: String = "",
    val color: String = "",
    val website: String = "",
    val noAuth: Boolean = false,
    val notice: JSONObject? = null,
    val modelsFetcher: JSONObject? = null,
) {
    val noticeText: String get() = notice?.optString("text").orEmpty()
    val apiKeyUrl: String get() = notice?.optString("apiKeyUrl").orEmpty()
    val signupUrl: String get() = notice?.optString("signupUrl").orEmpty()

    companion object {
        fun from(body: JSONObject): ProviderMeta = ProviderMeta(
            id = body.optString("id", ""),
            name = body.optString("name", body.optString("id", "")),
            alias = body.optString("alias", ""),
            color = body.optString("color", ""),
            website = body.optString("website", ""),
            noAuth = body.optBoolean("noAuth", false),
            notice = body.optJSONObject("notice"),
            modelsFetcher = body.optJSONObject("modelsFetcher"),
        )

        fun listFrom(arr: JSONArray): List<ProviderMeta> = (0 until arr.length())
            .map { from(arr.getJSONObject(it)) }
    }
}
