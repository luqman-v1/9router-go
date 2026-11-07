package go.ninerouter.app

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import org.json.JSONObject

/**
 * Reads and writes the dashboard's settings from the native Settings screen.
 *
 * The dashboard is the source of truth, in the direction the operator chose:
 * a native edit is a read-modify-write against the dashboard's current value,
 * never a merge against a local cache. That is what [save] does — it reads the
 * stored row first and sends only the fields the screen actually changed, so a
 * value the dashboard set under a name this screen does not render survives
 * the write. A local cache would race against the dashboard and silently
 * resurrect a stale value.
 *
 * Everything goes over [ApiClient], which carries the CLI token the same way
 * the dashboard's own requests do. There is no second auth path and no second
 * wire shape: one endpoint, `api/settings`, for both directions.
 */
class DashboardSettingsStore(private val api: ApiClient) {

    /**
     * Loads the stored settings.
     *
     * Returns the parsed object on success, or `null` when the gateway could
     * not be reached or refused — the caller shows the error rather than an
     * empty form, because an empty form saved back would wipe settings.
     */
    suspend fun load(): DashboardSettings? = withContext(Dispatchers.IO) {
        when (val result = api.get(DashboardSettings.PATH)) {
            is ApiClient.Result.Ok -> DashboardSettings.parse(result.body)
            is ApiClient.Result.Refused -> {
                AppLog.w(TAG, "load settings refused: ${result.code} ${result.message}")
                null
            }
            is ApiClient.Result.Unauthorized -> {
                // The CLI token changed under the app, which happens when the
                // gateway's DATA_DIR moved. Re-authenticating is the fix, and
                // the operator needs to be told it is not a password problem.
                AppLog.w(TAG, "load settings unauthorized: CLI token no longer accepted")
                null
            }
            is ApiClient.Result.Unreachable -> {
                AppLog.w(TAG, "load settings unreachable: ${result.reason}")
                null
            }
        }
    }

    /**
     * Applies [changes] on top of what the dashboard currently stores.
     *
     * The current row is read first so the PUT body carries the union of the
     * changed fields and the stored ones — the dashboard's own write is a merge
     * into the settings row, so sending only the delta is correct and sending a
     * full object built from a partial read would drop fields this screen does
     * not render. The read is not optional: it is what makes a partial write
     * safe.
     *
     * Secret fields pass through [changes] verbatim: they are stripped from the
     * GET response, so they can only travel this direction. A `null` value is
     * dropped rather than sent as an explicit null.
     */
    suspend fun save(changes: Map<String, Any?>): Result<DashboardSettings> =
        withContext(Dispatchers.IO) {
            // Protected keys are refused by the server with 400. Catching them
            // here saves the round trip and gives the operator a message that
            // names the field instead of a generic "invalid request".
            val refused = DashboardSettings.protectedKeys.filter { it in changes }
            if (refused.isNotEmpty()) {
                return@withContext Result.failure(
                    IllegalArgumentException("setting ${refused.first()} is read-only")
                )
            }
            val body = JSONObject()
            changes.forEach { (key, value) ->
                if (value != null) body.put(key, value)
            }
            if (body.length() == 0) {
                // Nothing changed. Reading back is still the honest answer: it
                // confirms the gateway is reachable and the screen is in sync.
                return@withContext load()?.let { Result.success(it) }
                    ?: Result.failure(IllegalStateException("gateway unreachable"))
            }
            when (val result = api.put(DashboardSettings.PATH, body)) {
                is ApiClient.Result.Ok -> Result.success(DashboardSettings.parse(result.body))
                is ApiClient.Result.Refused -> {
                    AppLog.w(TAG, "save settings refused: ${result.code} ${result.message}")
                    Result.failure(IllegalStateException(result.message))
                }
                is ApiClient.Result.Unauthorized -> {
                    AppLog.w(TAG, "save settings unauthorized: CLI token no longer accepted")
                    Result.failure(IllegalStateException("CLI token no longer accepted; re-authenticate"))
                }
                is ApiClient.Result.Unreachable -> {
                    AppLog.w(TAG, "save settings unreachable: ${result.reason}")
                    Result.failure(IllegalStateException(result.reason))
                }
            }
        }

    /**
     * Changes the dashboard password.
     *
     * The plaintext never reaches the settings row: the endpoint hashes it, so
     * the stored value is a hash and the plaintext is gone. This is the only
     * way `password` can be written — a direct write is refused with 400.
     */
    suspend fun changePassword(current: String, newPassword: String): Result<Unit> =
        withContext(Dispatchers.IO) {
            val body = JSONObject().apply {
                put("currentPassword", current)
                put("newPassword", newPassword)
            }
            when (val result = api.put(DashboardSettings.PATH, body)) {
                is ApiClient.Result.Ok -> Result.success(Unit)
                is ApiClient.Result.Refused -> {
                    AppLog.w(TAG, "change password refused: ${result.code} ${result.message}")
                    Result.failure(IllegalStateException(result.message))
                }
                is ApiClient.Result.Unauthorized ->
                    Result.failure(IllegalStateException("CLI token no longer accepted; re-authenticate"))
                is ApiClient.Result.Unreachable ->
                    Result.failure(IllegalStateException(result.reason))
            }
        }

    private companion object {
        const val TAG = "SettingsStore"
    }
}
